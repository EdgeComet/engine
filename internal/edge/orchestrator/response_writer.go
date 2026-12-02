package orchestrator

import (
	"bytes"
	"fmt"
	"strings"
	"time"

	"github.com/valyala/fasthttp"
	"go.uber.org/zap"

	"github.com/edgecomet/engine/internal/common/config"
	"github.com/edgecomet/engine/internal/edge/bypass"
	"github.com/edgecomet/engine/internal/edge/cache"
	"github.com/edgecomet/engine/internal/edge/edgectx"
	"github.com/edgecomet/engine/pkg/types"
)

const (
	weakETagPrefix  = "W/"
	varyWildcard    = "*"
	varyValueJoiner = ", "
)

// ResponseWriter handles all HTTP response writing operations
// Pure HTTP writing with no business logic or metrics
type ResponseWriter struct {
	// No dependencies needed - pure HTTP writing
}

// NewResponseWriter creates a new ResponseWriter instance
func NewResponseWriter() *ResponseWriter {
	return &ResponseWriter{}
}

// WriteRenderedResponse writes freshly rendered content to HTTP response
func (rw *ResponseWriter) WriteRenderedResponse(renderCtx *edgectx.RenderContext, body cache.Variant, statusCode int, redirectLocation string, serviceID string, headers map[string][]string) error {
	renderCtx.Logger.Info("Serving rendered content",
		zap.String("service_id", serviceID),
		zap.Int("status_code", statusCode),
		zap.Int("content_size", len(body.Body)),
		zap.String("content_encoding", body.ContentEncoding))

	// Set actual status code from rendered page
	renderCtx.HTTPCtx.Response.SetStatusCode(statusCode)

	// Set Location header for redirects (backwards compatibility)
	if statusCode >= 300 && statusCode < 400 && redirectLocation != "" {
		renderCtx.HTTPCtx.Response.Header.Set("Location", redirectLocation)
	}

	// Serve headers from rendered page (filter using safe_response_headers config)
	filteredHeaders := FilterHeaders(headers, renderCtx.ResolvedConfig.SafeResponseHeaders, statusCode, false)
	for name, values := range filteredHeaders {
		// Skip Location as it is handled explicitly above using redirectLocation
		if strings.EqualFold(name, "Location") || isContentLength(name) {
			continue
		}
		for _, value := range values {
			renderCtx.HTTPCtx.Response.Header.Add(name, value)
		}
	}

	// Set response headers
	renderCtx.HTTPCtx.Response.Header.Set("Content-Type", "text/html; charset=utf-8")
	renderCtx.HTTPCtx.Response.Header.Set(types.HeaderSource, types.SourceRender)
	rw.setMatchedRuleHeader(renderCtx)
	rw.writeBody(&renderCtx.HTTPCtx.Response, body)

	return nil
}

// WriteBypassResponse writes the bypass response to the HTTP context; body is bypassResp.Body or its stored gzip bytes.
func (rw *ResponseWriter) WriteBypassResponse(renderCtx *edgectx.RenderContext, bypassResp *bypass.BypassResponse, body cache.Variant) error {
	// Set status code
	renderCtx.HTTPCtx.Response.SetStatusCode(bypassResp.StatusCode)

	// Set content type
	renderCtx.HTTPCtx.Response.Header.Set("Content-Type", bypassResp.ContentType)

	// Set bypass source header
	renderCtx.HTTPCtx.Response.Header.Set(types.HeaderSource, types.SourceBypass)
	rw.setMatchedRuleHeader(renderCtx)

	// Always preserve Location for redirects (essential for proper redirect behavior)
	// Case-insensitive lookup per RFC 7230 (origin may send "location" lowercase)
	if bypassResp.StatusCode >= 300 && bypassResp.StatusCode < 400 {
		if locations, ok := getHeaderCaseInsensitive(bypassResp.Headers, "Location"); ok && len(locations) > 0 {
			renderCtx.HTTPCtx.Response.Header.Set("Location", locations[0])
		}
	}

	// Serve headers from bypass response (filter using safe_response_headers config)
	filteredHeaders := FilterHeaders(bypassResp.Headers, renderCtx.ResolvedConfig.SafeResponseHeaders, bypassResp.StatusCode, false)
	for name, values := range filteredHeaders {
		// Skip Location as it is handled explicitly above
		if strings.EqualFold(name, "Location") || isContentLength(name) {
			continue
		}
		for _, value := range values {
			renderCtx.HTTPCtx.Response.Header.Add(name, value)
		}
	}

	rw.writeBody(&renderCtx.HTTPCtx.Response, body)

	return nil
}

// WriteCacheResponse writes cached content to the HTTP context
// Supports both render cache and bypass cache
// Supports both file-based (FilePath) and memory-based (Content) serving
func (rw *ResponseWriter) WriteCacheResponse(renderCtx *edgectx.RenderContext, cacheEntry *cache.CacheMetadata, cacheResp *cache.CacheResponse) error {
	// Set status code
	renderCtx.HTTPCtx.Response.SetStatusCode(cacheEntry.StatusCode)

	// Set content type based on cache source
	if cacheEntry.Source == "bypass" {
		// Bypass cache: use content type from cached headers or default
		contentType := "text/html; charset=utf-8"
		if ct, exists := cacheEntry.Headers["Content-Type"]; exists && len(ct) > 0 {
			contentType = ct[0]
		}
		renderCtx.HTTPCtx.Response.Header.Set("Content-Type", contentType)
	} else {
		// Render cache: always text/html
		renderCtx.HTTPCtx.Response.Header.Set("Content-Type", "text/html; charset=utf-8")
	}

	// Set cache headers (source, hit/stale, age, matched rule)
	rw.setCacheHeaders(renderCtx, cacheEntry, cacheResp.CacheAge)

	// Serve headers from cache (re-filter against current config for security)
	filteredHeaders := FilterHeaders(cacheEntry.Headers, renderCtx.ResolvedConfig.SafeResponseHeaders, cacheEntry.StatusCode, false)
	servesLocation := isRedirectStatusCode(cacheEntry.StatusCode)
	for name, values := range filteredHeaders {
		// Mirrors the fresh-render path: Location belongs only on a 3xx. Entries written
		// before the save-side gate still carry one on a 200, so drop it at serve time too.
		if (!servesLocation && strings.EqualFold(name, "Location")) || isContentLength(name) {
			continue
		}
		for _, value := range values {
			renderCtx.HTTPCtx.Response.Header.Add(name, value)
		}
	}

	// Serve based on response type
	if cacheResp.IsMemoryBased() {
		rw.writeBody(&renderCtx.HTTPCtx.Response, cacheResp.Variant)

		renderCtx.Logger.Debug("Served cache from memory",
			zap.String("source", cacheEntry.Source),
			zap.Int("content_size", len(cacheResp.Body)),
			zap.String("content_encoding", cacheResp.ContentEncoding))

		return nil
	} else if cacheResp.IsFileBased() {
		// File-based serving: efficient file streaming
		err := renderCtx.HTTPCtx.Response.SendFile(cacheResp.FilePath)
		if err != nil {
			renderCtx.Logger.Error("Failed to serve cache file",
				zap.String("source", cacheEntry.Source),
				zap.String("file_path", cacheResp.FilePath),
				zap.Error(err))
			return fmt.Errorf("failed to send cache file: %w", err)
		}

		return nil
	} else {
		// Invalid state: neither file nor memory mode
		return fmt.Errorf("invalid cache response: neither FilePath nor Content is set")
	}
}

// WriteCachedMetadataResponse writes a metadata-only cached response (no file on disk).
// Handles both redirects (3xx with Location) and status overrides (404/410 from content processor).
// Sets the cache headers: EC-Source and EC-Cache-Age.
func (rw *ResponseWriter) WriteCachedMetadataResponse(renderCtx *edgectx.RenderContext, cacheEntry *cache.CacheMetadata) error {
	renderCtx.Logger.Debug("Serving cached metadata-only response",
		zap.Int("status_code", cacheEntry.StatusCode),
		zap.String("source", cacheEntry.Source))

	// Set status code
	renderCtx.HTTPCtx.Response.SetStatusCode(cacheEntry.StatusCode)

	// Set Location header from metadata (for redirects)
	if locations, ok := getHeaderCaseInsensitive(cacheEntry.Headers, "Location"); ok && len(locations) > 0 {
		renderCtx.HTTPCtx.Response.Header.Set("Location", locations[0])
	}

	// Serve other headers from cache (re-filter against current config for security)
	filteredHeaders := FilterHeaders(cacheEntry.Headers, renderCtx.ResolvedConfig.SafeResponseHeaders, cacheEntry.StatusCode, false)
	for name, values := range filteredHeaders {
		if strings.EqualFold(name, "Location") || isContentLength(name) {
			continue
		}
		for _, value := range values {
			renderCtx.HTTPCtx.Response.Header.Add(name, value)
		}
	}

	// Set cache headers (source, hit/stale, age, matched rule)
	cacheAge := renderCtx.HTTPCtx.Time().Sub(cacheEntry.CreatedAt)
	rw.setCacheHeaders(renderCtx, cacheEntry, cacheAge)

	// Body: empty for redirects, status text for 4xx/5xx
	if isRedirectStatusCode(cacheEntry.StatusCode) {
		renderCtx.HTTPCtx.Response.SetBodyString("")
	} else {
		renderCtx.HTTPCtx.Response.Header.Set("Content-Type", "text/plain; charset=utf-8")
		renderCtx.HTTPCtx.Response.SetBodyString(fasthttp.StatusMessage(cacheEntry.StatusCode))
	}

	return nil
}

// WriteStatusResponse writes a status action response (3xx, 4xx, 5xx)
func (rw *ResponseWriter) WriteStatusResponse(renderCtx *edgectx.RenderContext, statusConfig config.ResolvedStatusConfig) error {
	renderCtx.Logger.Info("URL matched status rule, returning status",
		zap.Int("status_code", statusConfig.Code),
		zap.String("reason", statusConfig.Reason))

	// Set status code
	renderCtx.HTTPCtx.Response.SetStatusCode(statusConfig.Code)

	// Set default headers
	renderCtx.HTTPCtx.Response.Header.Set("Content-Type", "text/plain; charset=utf-8")
	renderCtx.HTTPCtx.Response.Header.Set(types.HeaderSource, types.SourceStatus)
	rw.setMatchedRuleHeader(renderCtx)

	// Apply custom headers (can override defaults including Content-Type)
	for key, value := range statusConfig.Headers {
		renderCtx.HTTPCtx.Response.Header.Set(key, value)
	}

	// Generate response body based on status code class
	statusClass := statusConfig.Code / 100

	switch statusClass {
	case 3: // 3xx Redirects
		// For redirects, no body is needed (most clients ignore it)
		// Body is intentionally empty for redirect responses
		renderCtx.HTTPCtx.Response.SetBodyString("")

	case 4, 5: // 4xx and 5xx Errors
		// Get status text (e.g., "Not Found", "Forbidden", "Internal Server Error")
		statusText := fasthttp.StatusMessage(statusConfig.Code)

		var body string
		if statusConfig.Reason != "" {
			body = fmt.Sprintf("%s: %s", statusText, statusConfig.Reason)
		} else {
			body = statusText
		}

		renderCtx.HTTPCtx.Response.SetBodyString(body)

	default:
		// For other status codes (should not happen with validation), use status text
		renderCtx.HTTPCtx.Response.SetBodyString(fasthttp.StatusMessage(statusConfig.Code))
	}

	return nil
}

// writeBody sets the body, Content-Length, Content-Encoding, the Vary append and, when encoded, a weak ETag.
func (rw *ResponseWriter) writeBody(resp *fasthttp.Response, body cache.Variant) {
	if body.ContentEncoding != "" {
		resp.Header.SetContentEncoding(body.ContentEncoding)
		weakenETag(&resp.Header)
	}
	if body.VaryAcceptEncoding {
		appendVary(&resp.Header, fasthttp.HeaderAcceptEncoding)
	}
	resp.Header.SetContentLength(len(body.Body))
	resp.SetBody(body.Body)
}

// isContentLength reports Content-Length, which the writers always set from the body they send.
func isContentLength(name string) bool {
	return strings.EqualFold(name, fasthttp.HeaderContentLength)
}

// weakenETag marks a strong ETag weak: the encoded bytes differ from the identity body it names.
func weakenETag(header *fasthttp.ResponseHeader) {
	etag := header.Peek(fasthttp.HeaderETag)
	if len(etag) == 0 || bytes.HasPrefix(etag, []byte(weakETagPrefix)) {
		return
	}
	header.Set(fasthttp.HeaderETag, weakETagPrefix+string(etag))
}

// appendVary adds field to Vary as one combined line; a value that lists it or "*" is kept.
func appendVary(header *fasthttp.ResponseHeader, field string) {
	var listed []string
	for _, value := range header.PeekAll(fasthttp.HeaderVary) {
		for _, token := range bytes.Split(value, []byte{','}) {
			token = bytes.TrimSpace(token)
			if bytes.Equal(token, []byte(varyWildcard)) || bytes.EqualFold(token, []byte(field)) {
				return
			}
			if len(token) > 0 {
				listed = append(listed, string(token))
			}
		}
	}

	// Set replaces only the first Vary line, so every line goes before the combined one is set.
	header.Del(fasthttp.HeaderVary)
	header.Set(fasthttp.HeaderVary, strings.Join(append(listed, field), varyValueJoiner))
}

// setCacheHeaders sets the cache response headers: EC-Source (fresh vs stale per
// source) and EC-Cache-Age.
func (rw *ResponseWriter) setCacheHeaders(renderCtx *edgectx.RenderContext, cacheEntry *cache.CacheMetadata, cacheAge time.Duration) {
	isStale := false
	if cacheEntry.IsExpired() {
		expiredConfig := getExpiredConfigForSource(renderCtx, cacheEntry.Source)
		if expiredConfig.StaleTTL != nil {
			staleTTL := time.Duration(*expiredConfig.StaleTTL)
			if cacheEntry.IsStale(staleTTL) {
				isStale = true
			}
		}
	}

	var source string
	switch {
	case cacheEntry.Source == cache.SourceBypass && isStale:
		source = types.SourceBypassStale
	case cacheEntry.Source == cache.SourceBypass:
		source = types.SourceBypassCache
	case isStale:
		source = types.SourceRenderStale
	default:
		source = types.SourceRenderCache
	}
	renderCtx.HTTPCtx.Response.Header.Set(types.HeaderSource, source)
	renderCtx.HTTPCtx.Response.Header.Set(types.HeaderCacheAge, fmt.Sprintf("%d", int(cacheAge.Seconds())))
	rw.setMatchedRuleHeader(renderCtx)
}

// setMatchedRuleHeader sets EC-Matched-Rule when the matched rule has an explicit ID.
func (rw *ResponseWriter) setMatchedRuleHeader(renderCtx *edgectx.RenderContext) {
	if renderCtx.ResolvedConfig != nil && renderCtx.ResolvedConfig.MatchedRuleID != "" {
		renderCtx.HTTPCtx.Response.Header.Set(types.HeaderMatchedRule, renderCtx.ResolvedConfig.MatchedRuleID)
	}
}

func getExpiredConfigForSource(renderCtx *edgectx.RenderContext, source string) types.CacheExpiredConfig {
	if source == cache.SourceBypass {
		return renderCtx.ResolvedConfig.Bypass.Cache.Expired
	}
	return renderCtx.ResolvedConfig.Cache.Expired
}
