package recache

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/edgecomet/engine/internal/common/config"
	"github.com/edgecomet/engine/internal/edge/bypass"
	"github.com/edgecomet/engine/internal/edge/cache"
	"github.com/edgecomet/engine/internal/edge/edgectx"
	"github.com/edgecomet/engine/internal/edge/orchestrator"
	"github.com/edgecomet/engine/pkg/types"
)

const (
	readRequestID = "recache-1-0-read"

	htmlContentType = "text/html; charset=utf-8"
	jsonContentType = "application/json"
	jsonBody        = `{"items":[1,2,3]}`
	scriptMarker    = "window.recacheMarker"
	scriptPageHTML  = "<html><head><title>Page</title><script>" + scriptMarker + " = 1</script></head><body>rendered</body></html>"
	editedTitle     = "Edited by the content step"
	redirectFinal   = "https://example.com/destination"
)

// countingProcessor is a content step that counts its calls and answers with fn, or with no
// output when fn is nil.
type countingProcessor struct {
	calls int
	fn    func(input *orchestrator.ContentInput) *orchestrator.ContentOutput
}

func (p *countingProcessor) ProcessContent(_ context.Context, input *orchestrator.ContentInput) (*orchestrator.ContentOutput, error) {
	p.calls++
	if p.fn == nil {
		return nil, nil
	}
	return p.fn(input), nil
}

// bodyOrigin answers every request with 200, contentType and body.
func bodyOrigin(t *testing.T, contentType, body string) string {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(server.Close)
	return server.URL
}

// cachedBody is the body stored under key, decompressed.
func cachedBody(t *testing.T, rs *RecacheService, key *types.CacheKey) string {
	t.Helper()
	entry, err := rs.metadataStore.GetCacheEntry(context.Background(), key)
	require.NoError(t, err)
	require.NotNil(t, entry, "no cache entry")
	path, err := rs.metadataStore.GetAbsoluteFilePath(entry.FilePath)
	require.NoError(t, err)
	stored, err := os.ReadFile(path)
	require.NoError(t, err)
	body, err := cache.Decompress(stored, path)
	require.NoError(t, err)
	return string(body)
}

// withHost replaces the only host of rs with a copy that edit changed.
func withHost(rs *RecacheService, edit func(host *types.Host)) {
	host := rs.configManager.GetHosts()[0]
	edit(&host)
	rs.configManager = &stampConfigManager{hosts: []types.Host{host}}
}

// readRenderContext is the context ProcessRecache builds for url on the render service of
// stampRenderRecacheService.
func readRenderContext(t *testing.T, rs *RecacheService, url string) *edgectx.RenderContext {
	t.Helper()
	host := rs.configManager.GetHosts()[0]
	renderCtx, err := rs.buildRecacheContext(url, &host, 0, stampDimension, readRequestID)
	require.NoError(t, err)
	return renderCtx
}

// A bypass host with the bypass cache off: the recache would skip it, the read does not.
func TestReadPage_BypassReadsAndWritesNothing(t *testing.T) {
	originURL, received := stampOrigin(t, http.StatusOK)
	rs, emitter := successPathService(t)
	rs.bypassSvc = stampBypassService()
	renderCtx := cacheableNon200Context(originURL + "/page")
	renderCtx.ResolvedConfig.Action = types.ActionBypass
	renderCtx.ResolvedConfig.Bypass.Cache.Enabled = false
	renderCtx.Host.RenderKey = stampRenderKey

	page, err := rs.ReadPage(context.Background(), renderCtx)
	require.NoError(t, err)

	assert.Equal(t, stampRenderKey, received().Get(types.HeaderRenderKey), "the origin was fetched")
	assert.Equal(t, orchestrator.ServedFromBypass, page.Source)
	assert.Nil(t, page.Render)
	assert.Equal(t, http.StatusOK, page.StatusCode())
	assert.Equal(t, "text/html; charset=utf-8", page.ContentType())
	assert.Contains(t, string(page.Body()), "<title>Page</title>")
	assert.Equal(t, []string{"origin-200"}, page.Headers()[stampOriginMarker])
	assert.True(t, page.Processed())
	assert.False(t, page.StripScripts())
	assert.Equal(t, []string{stampRenderKey}, renderCtx.OriginRequestHeaders[types.HeaderRenderKey])

	entry, err := rs.metadataStore.GetCacheEntry(context.Background(), renderCtx.CacheKey)
	require.NoError(t, err)
	assert.Nil(t, entry, "a read writes no cache entry")
	assert.Empty(t, emitter.emitted, "a read emits no event")
}

func TestReadPage_RenderReadsAndWritesNothing(t *testing.T) {
	rs, emitter, sentRequest := stampRenderRecacheService(t, types.RenderResponse{
		Success:    true,
		HTML:       hookPageHTML,
		Headers:    map[string][]string{"content-type": {"text/html"}, "x-origin-marker": {"origin-200"}},
		Metrics:    types.PageMetrics{StatusCode: http.StatusOK, FinalURL: hookPageURL},
		RenderTime: time.Second,
	})
	renderCtx := readRenderContext(t, rs, hookPageURL)
	renderCtx.ResolvedConfig.Render.StripScripts = true

	page, err := rs.ReadPage(context.Background(), renderCtx)
	require.NoError(t, err)

	assert.Equal(t, hookPageURL, sentRequest().URL)
	assert.Equal(t, readRequestID, sentRequest().RequestID)
	assert.Equal(t, orchestrator.ServedFromRender, page.Source)
	assert.Equal(t, "rs-stamp-test", page.ServiceID)
	require.NotNil(t, page.Render)
	assert.Equal(t, time.Second, page.Render.RenderTime)
	assert.Equal(t, http.StatusOK, page.StatusCode())
	assert.Equal(t, hookPageURL, page.RedirectLocation())
	assert.Equal(t, "text/html", page.ContentType())
	assert.Equal(t, hookPageHTML, string(page.Body()))
	assert.True(t, page.Processed())
	assert.True(t, page.StripScripts(), "a render follows the render config")
	assert.Equal(t, []string{stampRenderKey}, renderCtx.OriginRequestHeaders[types.HeaderRenderKey])
	assert.Equal(t, []string{"origin-200"}, renderCtx.OriginResponseHeaders["x-origin-marker"])

	entry, err := rs.metadataStore.GetCacheEntry(context.Background(), renderCtx.CacheKey)
	require.NoError(t, err)
	assert.Nil(t, entry)
	assert.Empty(t, emitter.emitted)
}

func TestReadPage_ResolvesTheStoredFetchSpelling(t *testing.T) {
	t.Run("fetch", func(t *testing.T) {
		var requestURI string
		origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			requestURI = r.RequestURI
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(hookPageHTML))
		}))
		t.Cleanup(origin.Close)

		rs, _ := fetchURLService(t)
		rs.bypassSvc = stampBypassService()
		renderCtx := fetchURLContext(t, origin.URL+"/a,b/53")
		renderCtx.ResolvedConfig = &config.ResolvedConfig{Action: types.ActionBypass}
		seedFetchSpelling(t, rs, renderCtx, origin.URL+"/a%2Cb/53", fetchWriterID)

		_, err := rs.ReadPage(context.Background(), renderCtx)
		require.NoError(t, err)

		assert.Equal(t, "/a%2Cb/53", requestURI)
		assert.True(t, renderCtx.FetchExact)
	})

	t.Run("render", func(t *testing.T) {
		rs, _, sentRequest := stampRenderRecacheService(t, hookRenderResponse())
		renderCtx := readRenderContext(t, rs, fetchQueueURL)
		seedFetchSpelling(t, rs, renderCtx, fetchEncodedURL, fetchWriterID)

		_, err := rs.ReadPage(context.Background(), renderCtx)
		require.NoError(t, err)

		assert.Equal(t, fetchEncodedURL, sentRequest().URL)
	})
}

// Loopback is refused by the SSRF-safe dialer, so the fetch fails without touching the network.
func TestReadPage_TransportErrorIsClassified(t *testing.T) {
	rs, _ := successPathService(t)
	rs.bypassSvc = bypass.NewBypassService(&config.GlobalBypassConfig{}, zap.NewNop())
	renderCtx := cacheableNon200Context("http://127.0.0.1:1/page")
	renderCtx.ResolvedConfig.Action = types.ActionBypass
	renderCtx.Host.RenderKey = stampRenderKey

	page, err := rs.ReadPage(context.Background(), renderCtx)

	assert.Nil(t, page)
	var failure *recacheError
	require.ErrorAs(t, err, &failure)
	assert.Equal(t, types.ErrorTypeNetworkError, failure.errorType)
	assert.Equal(t, noOriginStatus, failure.statusCode)
	assert.False(t, failure.permanent)
	assert.Equal(t, []string{stampRenderKey}, renderCtx.OriginRequestHeaders[types.HeaderRenderKey], "the attempt is stamped for its failure row")
}

// A failed render comes back classified, and the tab is free again for the next read.
func TestReadPage_RenderFailureIsClassifiedAndReleasesTheTab(t *testing.T) {
	cases := []struct {
		name          string
		response      types.RenderResponse
		wantErrorType string
	}{
		{
			name:          "render failed",
			response:      types.RenderResponse{Success: false, ErrorType: types.ErrorTypeSoftTimeout, Error: "timed out"},
			wantErrorType: types.ErrorTypeSoftTimeout,
		},
		{
			name:          "status not captured",
			response:      types.RenderResponse{Success: true, HTML: hookPageHTML},
			wantErrorType: types.ErrorTypeStatusCaptureFailed,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rs, _, _ := stampRenderRecacheService(t, tc.response)

			for attempt := range 2 {
				page, err := rs.ReadPage(context.Background(), readRenderContext(t, rs, hookPageURL))

				assert.Nil(t, page)
				var failure *recacheError
				require.ErrorAs(t, err, &failure, "attempt %d", attempt)
				assert.Equal(t, tc.wantErrorType, failure.errorType, "attempt %d: a held tab would be render_unavailable", attempt)
				assert.False(t, failure.permanent)
			}
		})
	}
}

// The render service has one tab, so the second read renders only if the first released it.
func TestReadPage_ReleasesTheTab(t *testing.T) {
	rs, _, _ := stampRenderRecacheService(t, hookRenderResponse())

	for attempt := range 2 {
		_, err := rs.ReadPage(context.Background(), readRenderContext(t, rs, hookPageURL))
		require.NoError(t, err, "attempt %d", attempt)
	}
}

func TestPageRead_ServerError(t *testing.T) {
	const location = "https://example.com/elsewhere"

	cases := []struct {
		status        int
		wantErrorType string
	}{
		{status: http.StatusOK},
		{status: http.StatusMovedPermanently},
		{status: http.StatusNotFound},
		{status: 499},
		{status: http.StatusInternalServerError, wantErrorType: types.ErrorTypeOrigin5xx},
		{status: http.StatusServiceUnavailable, wantErrorType: types.ErrorTypeOrigin5xx},
	}

	for _, tc := range cases {
		for _, page := range []*PageRead{
			{Source: orchestrator.ServedFromBypass, Bypass: &bypass.BypassResponse{
				StatusCode: tc.status,
				Headers:    map[string][]string{"Location": {location}},
			}},
			{Source: orchestrator.ServedFromRender, Render: &orchestrator.RenderServiceResult{
				StatusCode:       tc.status,
				RedirectLocation: location,
			}},
		} {
			err := page.ServerError()
			if tc.wantErrorType == "" {
				assert.True(t, err == nil, "status %d: a plain nil, not a nil *recacheError", tc.status)
				continue
			}
			var failure *recacheError
			require.ErrorAs(t, err, &failure)
			assert.Equal(t, tc.wantErrorType, failure.errorType)
			assert.Equal(t, tc.status, failure.statusCode)
			assert.False(t, failure.permanent)
			assert.Empty(t, failure.redirectTo, "a 5xx failure carries no location")
		}
	}
}

func TestPageRead_Processed(t *testing.T) {
	cases := []struct {
		name        string
		contentType string
		wantRender  bool
		wantFetch   bool
	}{
		{name: "html", contentType: "text/html; charset=utf-8", wantRender: true, wantFetch: true},
		{name: "no content type", contentType: "", wantRender: true, wantFetch: true},
		{name: "json", contentType: "application/json", wantRender: true, wantFetch: false},
		{name: "pdf", contentType: "application/pdf", wantRender: false, wantFetch: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rendered := &PageRead{Source: orchestrator.ServedFromRender, Render: &orchestrator.RenderServiceResult{
				Headers: map[string][]string{"content-type": {tc.contentType}},
			}}
			fetched := &PageRead{Source: orchestrator.ServedFromBypass, Bypass: &bypass.BypassResponse{ContentType: tc.contentType}}

			assert.Equal(t, tc.wantRender, rendered.Processed())
			assert.Equal(t, tc.wantFetch, fetched.Processed())
		})
	}
}

// A cacheable body that is not HTML is cached as fetched, and the content step never sees it.
func TestProcessBypassRecache_NonHTMLIsCachedUnprocessed(t *testing.T) {
	require.True(t, orchestrator.IsCacheableContentType(jsonContentType))
	require.False(t, orchestrator.IsHTMLContentTypeValue(jsonContentType))
	originURL := bodyOrigin(t, jsonContentType, jsonBody)
	rs, emitter := successPathService(t)
	rs.bypassSvc = stampBypassService()
	processor := &countingProcessor{}
	rs.contentProcessor = processor
	renderCtx := cacheableNon200Context(originURL + "/data.json")
	renderCtx.ResolvedConfig.Action = types.ActionBypass

	require.NoError(t, rs.processBypassRecache(context.Background(), renderCtx.TargetURL, renderCtx, time.Now()))

	assert.Zero(t, processor.calls)
	assert.Equal(t, jsonBody, cachedBody(t, rs, renderCtx.CacheKey))
	require.Len(t, emitter.emitted, 1)
	assert.Nil(t, emitter.emitted[0].PageSEO)
}

func TestProcessRecache_RenderStripsScriptsByTheRenderConfig(t *testing.T) {
	cases := []struct {
		name         string
		stripScripts bool
		wantScript   bool
	}{
		{name: "strip_scripts true", stripScripts: true, wantScript: false},
		{name: "strip_scripts false", stripScripts: false, wantScript: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			response := hookRenderResponse()
			response.HTML = scriptPageHTML
			rs, emitter, _ := stampRenderRecacheService(t, response)
			withHost(rs, func(host *types.Host) { host.Render.StripScripts = &tc.stripScripts })

			require.NoError(t, rs.ProcessRecache(context.Background(), hookPageURL, 1, 0, types.RecacheModeRender))

			require.Len(t, emitter.emitted, 1)
			body := cachedBody(t, rs, &types.CacheKey{HostID: 1, DimensionID: 0, URLHash: emitter.emitted[0].URLHash})
			assert.Contains(t, body, "<title>Page</title>")
			if tc.wantScript {
				assert.Contains(t, body, scriptMarker)
			} else {
				assert.NotContains(t, body, scriptMarker)
			}
		})
	}
}

// The bypass path never strips scripts, even with the render config's strip_scripts on: a body
// the content step edited is cached with its scripts.
func TestProcessBypassRecache_EditedHTMLKeepsScripts(t *testing.T) {
	originURL := bodyOrigin(t, htmlContentType, scriptPageHTML)
	rs, _ := successPathService(t)
	rs.bypassSvc = stampBypassService()
	processor := &countingProcessor{fn: func(input *orchestrator.ContentInput) *orchestrator.ContentOutput {
		input.Doc.GoQueryDoc().Find("title").SetText(editedTitle)
		return &orchestrator.ContentOutput{Modified: true}
	}}
	rs.contentProcessor = processor
	renderCtx := cacheableNon200Context(originURL + "/page")
	renderCtx.ResolvedConfig.Action = types.ActionBypass
	renderCtx.ResolvedConfig.Render.StripScripts = true

	require.NoError(t, rs.processBypassRecache(context.Background(), renderCtx.TargetURL, renderCtx, time.Now()))

	assert.Equal(t, 1, processor.calls)
	body := cachedBody(t, rs, renderCtx.CacheKey)
	assert.Contains(t, body, editedTitle, "the edited body is the one cached")
	assert.Contains(t, body, scriptMarker)
}

// A render redirect the host does not cache fails with the render's final URL as redirect_to.
func TestProcessRecache_RenderUncacheableRedirectKeepsTheFinalURL(t *testing.T) {
	rs, emitter, _ := stampRenderRecacheService(t, types.RenderResponse{
		Success: true,
		Headers: map[string][]string{"content-type": {"text/html"}},
		Metrics: types.PageMetrics{StatusCode: http.StatusMovedPermanently, FinalURL: redirectFinal},
	})
	withHost(rs, func(host *types.Host) {
		host.Render.Cache = &types.RenderCacheConfig{StatusCodes: []int{http.StatusOK}}
	})

	err := rs.ProcessRecache(context.Background(), hookPageURL, 1, 0, types.RecacheModeRender)

	var failure *recacheError
	require.ErrorAs(t, err, &failure)
	assert.Equal(t, types.ErrorTypeOriginRedirect, failure.errorType)
	require.Len(t, emitter.emitted, 1)
	event := emitter.emitted[0]
	assert.Equal(t, types.ErrorTypeOriginRedirect, event.ErrorType)
	assert.Equal(t, http.StatusMovedPermanently, event.StatusCode)
	assert.Equal(t, redirectFinal, event.RedirectTo)
}
