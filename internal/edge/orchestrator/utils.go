package orchestrator

import (
	"bytes"
	"fmt"
	"net/url"

	"github.com/valyala/fasthttp"

	"github.com/edgecomet/engine/internal/common/urlutil"
	"github.com/edgecomet/engine/internal/edge/edgectx"
)

// ExtractURL extracts and validates URL from the query parameter.
// When ssrfProtection is true, private IP literals are rejected.
func ExtractURL(renderCtx *edgectx.RenderContext, ssrfProtection bool) (string, error) {
	urlParam := renderCtx.HTTPCtx.QueryArgs().Peek("url")
	if len(urlParam) == 0 {
		return "", fmt.Errorf("missing required 'url' query parameter")
	}

	targetURL := string(urlParam)

	if len(targetURL) > urlutil.MaxURLLength {
		return "", fmt.Errorf("URL exceeds maximum length of %d characters", urlutil.MaxURLLength)
	}

	parsedURL, err := url.Parse(targetURL)
	if err != nil {
		return "", fmt.Errorf("failed to parse URL: %w", err)
	}

	if parsedURL.Scheme != "http" && parsedURL.Scheme != "https" {
		return "", fmt.Errorf("only HTTP and HTTPS schemes are supported")
	}

	if parsedURL.Host == "" {
		return "", fmt.Errorf("URL must have a valid host")
	}

	if ssrfProtection {
		if err := urlutil.ValidateHostNotPrivateIP(parsedURL.Hostname()); err != nil {
			return "", fmt.Errorf("SSRF protection: %w", err)
		}
	}

	return targetURL, nil
}

// requestAcceptEncoding returns the request's Accept-Encoding, every field line joined into one list.
func requestAcceptEncoding(renderCtx *edgectx.RenderContext) []byte {
	values := renderCtx.HTTPCtx.Request.Header.PeekAll(fasthttp.HeaderAcceptEncoding)
	if len(values) == 1 {
		return values[0]
	}
	return bytes.Join(values, []byte{','})
}
