package orchestrator

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"

	"github.com/edgecomet/engine/internal/common/config"
	"github.com/edgecomet/engine/internal/edge/bypass"
	"github.com/edgecomet/engine/internal/edge/cache"
	"github.com/edgecomet/engine/internal/edge/edgectx"
	"github.com/edgecomet/engine/internal/edge/metrics"
	"github.com/edgecomet/engine/pkg/types"
)

const (
	freshEncodingFamily = "origin_headers_stamp_test_eg_cache_served_encoding_total"
	freshContentType    = "text/html; charset=utf-8"
	freshSmallBody      = "<html><body>small</body></html>"
)

var freshPage = "<html><head><title>fresh</title></head><body>" +
	strings.Repeat("<p>a fresh page well above the compression threshold</p>", 60) + "</body></html>"

func freshEncodingCount(t *testing.T, stored, sent string) float64 {
	t.Helper()
	return counterValue(t, freshEncodingFamily, map[string]string{"path": metrics.ServedPathFresh, "stored": stored, "sent": sent})
}

// freshOrigin answers every request with body as HTML and a strong ETag.
func freshOrigin(t *testing.T, statusCode int, body string) string {
	t.Helper()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", freshContentType)
		w.Header().Set("ETag", strongETag)
		if statusCode >= http.StatusMultipleChoices && statusCode < http.StatusBadRequest {
			w.Header().Set("Location", "/elsewhere")
		}
		w.WriteHeader(statusCode)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// freshBypassCtx caches bypass responses with the given status code under algorithm.
func freshBypassCtx(t *testing.T, originURL, algorithm string, statusCode int, acceptEncoding string) *edgectx.RenderContext {
	t.Helper()

	renderCtx := stampRenderContext(t, originURL)
	renderCtx.ResolvedConfig.Compression = algorithm
	renderCtx.ResolvedConfig.SafeResponseHeaders = []string{"Content-Type", "ETag", "Location"}
	renderCtx.ResolvedConfig.Bypass.Cache = config.ResolvedBypassCacheConfig{
		Enabled:     true,
		TTL:         time.Hour,
		StatusCodes: []int{statusCode},
	}
	if acceptEncoding != "" {
		renderCtx.HTTPCtx.Request.Header.Set(fasthttp.HeaderAcceptEncoding, acceptEncoding)
	}
	return renderCtx
}

// storedFileOf returns the bytes of the entry the request just wrote.
func (h *stampHarness) storedFileOf(t *testing.T, renderCtx *edgectx.RenderContext) (*cache.CacheMetadata, []byte) {
	t.Helper()

	entry, err := h.metadata.GetCacheEntry(context.Background(), renderCtx.CacheKey)
	require.NoError(t, err)
	require.NotNil(t, entry)
	absolutePath, err := h.metadata.GetAbsoluteFilePath(entry.FilePath)
	require.NoError(t, err)
	stored, err := os.ReadFile(absolutePath)
	require.NoError(t, err)
	return entry, stored
}

func TestServeBypass_FreshGzipResponse(t *testing.T) {
	t.Run("a gzip client gets the bytes just stored", func(t *testing.T) {
		h := newStampHarnessWith(t, true)
		renderCtx := freshBypassCtx(t, freshOrigin(t, http.StatusOK, freshPage), types.CompressionGzip, http.StatusOK, acceptGzipBr)
		before := freshEncodingCount(t, types.CompressionGzip, metrics.ServedEncodingGzip)

		result, err := h.ro.serveBypass(renderCtx, "test")

		require.NoError(t, err)
		require.Equal(t, ServedFromBypass, result.Source)
		entry, stored := h.storedFileOf(t, renderCtx)
		assert.True(t, strings.HasSuffix(entry.FilePath, types.ExtGzip))
		resp := &renderCtx.HTTPCtx.Response
		assert.Equal(t, stored, resp.Body())
		assert.Equal(t, freshPage, string(gunzipBody(t, resp.Body())))
		assert.Equal(t, cache.ContentEncodingGzip, string(resp.Header.ContentEncoding()))
		assert.Equal(t, len(stored), resp.Header.ContentLength())
		assert.Equal(t, fasthttp.HeaderAcceptEncoding, string(resp.Header.Peek(fasthttp.HeaderVary)))
		assert.Equal(t, weakETag, string(resp.Header.Peek(fasthttp.HeaderETag)))
		assert.Equal(t, int64(len(freshPage)), result.BytesServed, "page_size is the decoded size")
		assert.Equal(t, before+1, freshEncodingCount(t, types.CompressionGzip, metrics.ServedEncodingGzip))
	})

	t.Run("an identity client gets the page with Vary", func(t *testing.T) {
		h := newStampHarnessWith(t, true)
		renderCtx := freshBypassCtx(t, freshOrigin(t, http.StatusOK, freshPage), types.CompressionGzip, http.StatusOK, "")
		before := freshEncodingCount(t, types.CompressionGzip, metrics.ServedEncodingIdentity)

		_, err := h.ro.serveBypass(renderCtx, "test")

		require.NoError(t, err)
		resp := &renderCtx.HTTPCtx.Response
		assert.Equal(t, freshPage, string(resp.Body()))
		assert.Empty(t, resp.Header.ContentEncoding())
		assert.Equal(t, fasthttp.HeaderAcceptEncoding, string(resp.Header.Peek(fasthttp.HeaderVary)))
		assert.Equal(t, strongETag, string(resp.Header.Peek(fasthttp.HeaderETag)))
		assert.Equal(t, before+1, freshEncodingCount(t, types.CompressionGzip, metrics.ServedEncodingIdentity))
	})
}

func TestServeBypass_FreshIdentityCases(t *testing.T) {
	tests := []struct {
		name         string
		serveEncoded bool
		statusCode   int
		body         string
		algorithm    string
		cacheTTL     time.Duration
		wantStored   string
	}{
		{"bypass cache TTL 0", true, http.StatusOK, freshPage, types.CompressionGzip, 0, types.CompressionNone},
		{"body under 1024 bytes", true, http.StatusOK, freshSmallBody, types.CompressionGzip, time.Hour, types.CompressionNone},
		{"redirect", true, http.StatusMovedPermanently, freshPage, types.CompressionGzip, time.Hour, types.CompressionNone},
		{"snappy storage", true, http.StatusOK, freshPage, types.CompressionSnappy, time.Hour, types.CompressionSnappy},
		{"serve_encoded off", false, http.StatusOK, freshPage, types.CompressionGzip, time.Hour, types.CompressionGzip},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newStampHarnessWith(t, tt.serveEncoded)
			renderCtx := freshBypassCtx(t, freshOrigin(t, tt.statusCode, tt.body), tt.algorithm, tt.statusCode, acceptGzipBr)
			renderCtx.ResolvedConfig.Bypass.Cache.TTL = tt.cacheTTL
			before := freshEncodingCount(t, tt.wantStored, metrics.ServedEncodingIdentity)

			result, err := h.ro.serveBypass(renderCtx, "test")

			require.NoError(t, err)
			resp := &renderCtx.HTTPCtx.Response
			assert.Equal(t, tt.statusCode, resp.StatusCode())
			assert.Equal(t, tt.body, string(resp.Body()))
			assert.Empty(t, resp.Header.ContentEncoding())
			assert.Empty(t, resp.Header.Peek(fasthttp.HeaderVary))
			assert.Equal(t, strongETag, string(resp.Header.Peek(fasthttp.HeaderETag)))
			assert.Equal(t, int64(len(tt.body)), result.BytesServed)
			assert.Equal(t, before+1, freshEncodingCount(t, tt.wantStored, metrics.ServedEncodingIdentity))
		})
	}
}

func TestExecuteRender_FreshGzipResponse(t *testing.T) {
	newRenderCtx := func(t *testing.T, h *stampHarness, statusCode int, acceptEncoding string) *edgectx.RenderContext {
		renderCtx := stampRenderContext(t, "https://example.com/page")
		renderCtx.ResolvedConfig.Compression = types.CompressionGzip
		renderCtx.ResolvedConfig.Cache = config.ResolvedCacheConfig{TTL: time.Hour, StatusCodes: []int{http.StatusOK}}
		renderCtx.HTTPCtx.Request.Header.Set(fasthttp.HeaderAcceptEncoding, acceptEncoding)
		h.seedRenderService(t, stampRenderService(t, types.RenderResponse{
			Success: true,
			HTML:    freshPage,
			Headers: map[string][]string{"content-type": {freshContentType}},
			Metrics: types.PageMetrics{StatusCode: statusCode},
		}))
		return renderCtx
	}

	t.Run("a gzip client gets the bytes just stored", func(t *testing.T) {
		h := newStampHarnessWith(t, true)
		renderCtx := newRenderCtx(t, h, http.StatusOK, acceptGzipBr)

		result, err := h.ro.executeRenderWithExplicitServing(renderCtx, nil)

		require.NoError(t, err)
		require.Equal(t, ServedFromRender, result.Source)
		entry, stored := h.storedFileOf(t, renderCtx)
		decoded, err := cache.Decompress(stored, entry.FilePath)
		require.NoError(t, err)
		resp := &renderCtx.HTTPCtx.Response
		assert.Equal(t, stored, resp.Body())
		assert.Equal(t, cache.ContentEncodingGzip, string(resp.Header.ContentEncoding()))
		assert.Equal(t, fasthttp.HeaderAcceptEncoding, string(resp.Header.Peek(fasthttp.HeaderVary)))
		assert.Equal(t, int64(len(decoded)), result.BytesServed, "page_size is the decoded size")
	})

	t.Run("a 5xx served without stale cache stays identity", func(t *testing.T) {
		h := newStampHarnessWith(t, true)
		renderCtx := newRenderCtx(t, h, http.StatusBadGateway, acceptGzipBr)
		before := freshEncodingCount(t, types.CompressionNone, metrics.ServedEncodingIdentity)

		result, err := h.ro.executeRenderWithExplicitServing(renderCtx, nil)

		require.NoError(t, err)
		require.Equal(t, http.StatusBadGateway, result.StatusCode)
		resp := &renderCtx.HTTPCtx.Response
		assert.Equal(t, freshPage, string(resp.Body()))
		assert.Empty(t, resp.Header.ContentEncoding())
		assert.Empty(t, resp.Header.Peek(fasthttp.HeaderVary))
		assert.Equal(t, before+1, freshEncodingCount(t, types.CompressionNone, metrics.ServedEncodingIdentity))
	})
}

func TestSaveCache_ReturnsStoredBody(t *testing.T) {
	saveBypass := func(t *testing.T, algorithm string, statusCode int, body string) (StoredBody, *CacheCoordinator, *edgectx.RenderContext) {
		cc, _ := newOverrideCacheCoordinator(t)
		renderCtx := overrideRenderCtx(&types.CacheKey{HostID: 1, DimensionID: 1, URLHash: 0xf5})
		renderCtx.ResolvedConfig.Compression = algorithm
		renderCtx.ResolvedConfig.Bypass.Cache.TTL = time.Hour
		stored, err := cc.SaveBypassCache(renderCtx, &bypass.BypassResponse{
			StatusCode: statusCode,
			Body:       []byte(body),
			Headers:    map[string][]string{"Location": {"/elsewhere"}},
		}, nil)
		require.NoError(t, err)
		return stored, cc, renderCtx
	}

	t.Run("a compressed body comes back with its format", func(t *testing.T) {
		stored, cc, renderCtx := saveBypass(t, types.CompressionGzip, http.StatusOK, freshPage)

		entry, exists := cc.LookupCacheRaw(renderCtx)
		require.True(t, exists)
		absolutePath, err := cc.metadata.GetAbsoluteFilePath(entry.FilePath)
		require.NoError(t, err)
		onDisk, err := os.ReadFile(absolutePath)
		require.NoError(t, err)
		assert.Equal(t, types.CompressionGzip, stored.Algorithm)
		assert.Equal(t, onDisk, stored.Bytes)
	})

	for _, tt := range []struct {
		name       string
		algorithm  string
		statusCode int
		body       string
	}{
		{"raw storage", types.CompressionNone, http.StatusOK, freshPage},
		{"small body", types.CompressionGzip, http.StatusOK, freshSmallBody},
		{"redirect", types.CompressionGzip, http.StatusMovedPermanently, freshPage},
	} {
		t.Run(tt.name+" returns nothing", func(t *testing.T) {
			stored, _, _ := saveBypass(t, tt.algorithm, tt.statusCode, tt.body)
			assert.Equal(t, StoredBody{}, stored)
			assert.Equal(t, types.CompressionNone, stored.algorithmLabel())
		})
	}

	t.Run("a failed save returns nothing", func(t *testing.T) {
		cc, mr := newOverrideCacheCoordinator(t)
		renderCtx := overrideRenderCtx(&types.CacheKey{HostID: 1, DimensionID: 1, URLHash: 0xf6})
		renderCtx.ResolvedConfig.Compression = types.CompressionGzip
		mr.Close()

		stored, err := cc.SaveCache(renderCtx, []byte(freshPage), http.StatusOK, nil, cache.SourceBypass, time.Hour, 0, false, types.IndexStatusIndexable, "")

		require.Error(t, err)
		assert.Equal(t, StoredBody{}, stored)
	})
}
