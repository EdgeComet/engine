package recache

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"

	"github.com/edgecomet/engine/internal/edge/bypass"
	"github.com/edgecomet/engine/internal/edge/edgectx"
	"github.com/edgecomet/engine/internal/edge/events"
	"github.com/edgecomet/engine/internal/edge/orchestrator"
	"github.com/edgecomet/engine/pkg/types"
)

const (
	hookPageURL  = "https://example.com/page"
	hookPageHTML = "<html><head><title>Page</title></head><body>rendered</body></html>"
)

func hookRenderResponse() types.RenderResponse {
	return types.RenderResponse{
		Success: true,
		HTML:    hookPageHTML,
		Headers: map[string][]string{"content-type": {"text/html"}},
		Metrics: types.PageMetrics{StatusCode: http.StatusOK},
	}
}

// hookAnswering is a hook that counts its calls and answers with the given result.
func hookAnswering(handled bool, err error, asked *int) RecacheHook {
	return func(context.Context, *edgectx.RenderContext) (bool, error) {
		*asked++
		return handled, err
	}
}

func hookRecacheRequest() RecacheRequest {
	return RecacheRequest{URL: hookPageURL, HostID: 1, DimensionID: 0, Mode: types.RecacheModeRender}
}

func renderCacheEntry(t *testing.T, rs *RecacheService, urlHash uint64) bool {
	t.Helper()
	entry, err := rs.metadataStore.GetCacheEntry(context.Background(), &types.CacheKey{HostID: 1, DimensionID: 0, URLHash: urlHash})
	require.NoError(t, err)
	return entry != nil
}

// Without a hook, and with a hook that does not take the recache, the URL is rendered and cached.
// An error next to handled false is ignored.
func TestRecacheHook_NotHandledRecachesAsBefore(t *testing.T) {
	cases := []struct {
		name      string
		hook      bool
		err       error
		wantAsked int
	}{
		{name: "no hook"},
		{name: "not handled", hook: true, wantAsked: 1},
		{name: "not handled with an error", hook: true, err: errors.New("lookup failed"), wantAsked: 1},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rs, emitter, sentRequest := stampRenderRecacheService(t, hookRenderResponse())
			asked := 0
			if tc.hook {
				rs.SetRecacheHook(hookAnswering(false, tc.err, &asked))
			}

			require.NoError(t, rs.ProcessRecache(context.Background(), hookPageURL, 1, 0, types.RecacheModeRender))

			assert.Equal(t, tc.wantAsked, asked)
			assert.Equal(t, stampRenderKey, sentRequest().RenderKey, "the page was rendered")
			require.Len(t, emitter.emitted, 1)
			assert.Equal(t, http.StatusOK, emitter.emitted[0].StatusCode)
			assert.Empty(t, emitter.emitted[0].ErrorType)
			assert.True(t, renderCacheEntry(t, rs, emitter.emitted[0].URLHash), "the render was cached")
		})
	}
}

// A hook that takes the recache and succeeds is the success outcome. The recache itself renders
// nothing, writes nothing and emits nothing, and the pre-render slot is not asked.
func TestRecacheHook_HandledSuccess(t *testing.T) {
	rs, emitter, sentRequest := stampRenderRecacheService(t, hookRenderResponse())
	asked, preRenderAsked := 0, 0
	rs.SetRecacheHook(hookAnswering(true, nil, &asked))
	rs.SetPreRenderHook(func(context.Context, *edgectx.RenderContext) (*orchestrator.PreRenderDecision, error) {
		preRenderAsked++
		return nil, nil
	})

	ctx, envelope := postRecache(t, rs, hookRecacheRequest())

	assert.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode())
	assert.Equal(t, types.RecacheOutcomeCached, envelope.Data.Outcome)
	assert.Equal(t, 1, asked)
	assert.Zero(t, preRenderAsked)
	assert.Empty(t, sentRequest().URL, "nothing was rendered")
	assert.Empty(t, emitter.emitted)
	assert.False(t, renderCacheEntry(t, rs, fetchURLContext(t, hookPageURL).URLHash))
}

func TestRecacheHook_HandledSkipWritesNoEvent(t *testing.T) {
	rs, emitter, sentRequest := stampRenderRecacheService(t, hookRenderResponse())
	asked := 0
	rs.SetRecacheHook(hookAnswering(true, fmt.Errorf("%w: cannot tell", ErrRecacheSkipped), &asked))

	ctx, envelope := postRecache(t, rs, hookRecacheRequest())

	assert.Equal(t, fasthttp.StatusOK, ctx.Response.StatusCode())
	assert.Equal(t, types.RecacheOutcomeSkipped, envelope.Data.Outcome)
	assert.Contains(t, envelope.Data.Reason, "cannot tell")
	assert.Equal(t, 1, asked)
	assert.Empty(t, sentRequest().URL)
	assert.Empty(t, emitter.emitted, "a skip writes no event")
}

// Any other error is the recache's failure: one failure row and the retry instruction its class
// earns. A classified error passes through unchanged.
func TestRecacheHook_HandledErrorIsOneFailure(t *testing.T) {
	serverError := (&PageRead{
		Source: orchestrator.ServedFromBypass,
		Bypass: &bypass.BypassResponse{StatusCode: http.StatusServiceUnavailable},
	}).ServerError()

	cases := []struct {
		name          string
		err           error
		wantErrorType string
		wantStatus    int
	}{
		{name: "unclassified", err: errors.New("boom"), wantErrorType: types.ErrorTypeUnknown},
		{name: "classified", err: serverError, wantErrorType: types.ErrorTypeOrigin5xx, wantStatus: http.StatusServiceUnavailable},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rs, emitter, _ := stampRenderRecacheService(t, hookRenderResponse())
			asked := 0
			rs.SetRecacheHook(hookAnswering(true, tc.err, &asked))

			ctx, envelope := postRecache(t, rs, hookRecacheRequest())

			assert.Equal(t, fasthttp.StatusInternalServerError, ctx.Response.StatusCode(), "both classes are retryable")
			assert.Equal(t, types.RecacheOutcomeFailed, envelope.Data.Outcome)
			assert.Equal(t, tc.wantErrorType, envelope.Data.ErrorType)
			require.Len(t, emitter.emitted, 1)
			event := emitter.emitted[0]
			assert.Equal(t, events.EventTypePrecache, event.EventType)
			assert.Equal(t, tc.wantErrorType, event.ErrorType)
			assert.Equal(t, tc.wantStatus, event.StatusCode)
			assert.Empty(t, event.RuleIDs)
		})
	}
}

func TestRecacheHook_PanicIsAFailure(t *testing.T) {
	rs, emitter, sentRequest := stampRenderRecacheService(t, hookRenderResponse())
	core, logs := observer.New(zapcore.ErrorLevel)
	rs.logger = zap.New(core)
	rs.SetRecacheHook(func(context.Context, *edgectx.RenderContext) (bool, error) {
		panic("hook bug")
	})

	var err error
	require.NotPanics(t, func() {
		err = rs.ProcessRecache(context.Background(), hookPageURL, 1, 0, types.RecacheModeRender)
	})

	var failure *recacheError
	require.ErrorAs(t, err, &failure)
	assert.Equal(t, types.ErrorTypeUnknown, failure.errorType)
	assert.False(t, failure.permanent)
	assert.Contains(t, failure.message, "hook bug")
	assert.Empty(t, sentRequest().URL, "the recache does not go on after a panic")
	require.Len(t, emitter.emitted, 1)
	assert.Equal(t, types.ErrorTypeUnknown, emitter.emitted[0].ErrorType)
	assert.Equal(t, 1, logs.FilterMessage("Recache hook panicked").Len())
}

// The live path answers a status action before any hook.
func TestRecacheHook_NotAskedForAStatusAction(t *testing.T) {
	rs := statusRuleService()
	asked := 0
	rs.SetRecacheHook(hookAnswering(true, nil, &asked))

	err := rs.ProcessRecache(context.Background(), "https://example.com/blocked", 1, 0, "")

	assert.True(t, errors.Is(err, ErrRecacheSkipped), "got: %v", err)
	assert.Zero(t, asked)
}

// The hook sees the action the mode override chose, and a mode:render the URL cannot honour fails
// before the hook is asked.
func TestRecacheHook_AskedAfterTheModeOverride(t *testing.T) {
	cases := []struct {
		name       string
		dimAction  types.URLRuleAction
		mode       string
		wantAction types.URLRuleAction
	}{
		{name: "mode render on a bypass dimension", dimAction: types.ActionBypass, mode: types.RecacheModeRender, wantAction: types.ActionRender},
		{name: "mode bypass on a render dimension", mode: types.RecacheModeBypass, wantAction: types.ActionBypass},
		{name: "no mode on a bypass dimension", dimAction: types.ActionBypass, wantAction: types.ActionBypass},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rs, _, _ := stampRenderRecacheService(t, hookRenderResponse())
			host := rs.configManager.GetHosts()[0]
			host.Dimensions = map[string]types.Dimension{stampDimension: {ID: 0, Action: tc.dimAction}}
			rs.configManager = &stampConfigManager{hosts: []types.Host{host}}
			var seen types.URLRuleAction
			rs.SetRecacheHook(func(_ context.Context, renderCtx *edgectx.RenderContext) (bool, error) {
				seen = renderCtx.ResolvedConfig.Action
				return true, nil
			})

			require.NoError(t, rs.ProcessRecache(context.Background(), hookPageURL, 1, 0, tc.mode))
			assert.Equal(t, tc.wantAction, seen)
		})
	}

	t.Run("unsupported mode render", func(t *testing.T) {
		rs, _, _ := stampRenderRecacheService(t, hookRenderResponse())
		host := rs.configManager.GetHosts()[0]
		host.URLRules = []types.URLRule{{Match: "/page", Action: types.ActionBypass}}
		rs.configManager = &stampConfigManager{hosts: []types.Host{host}}
		asked := 0
		rs.SetRecacheHook(hookAnswering(true, nil, &asked))

		err := rs.ProcessRecache(context.Background(), hookPageURL, 1, 0, types.RecacheModeRender)

		var failure *recacheError
		require.ErrorAs(t, err, &failure)
		assert.True(t, failure.permanent)
		assert.Zero(t, asked)
	})
}

// A hook reads the page of a bypass host whose bypass cache is off, the case the recache itself
// skips: the read reaches the origin, and nothing is cached or emitted by the recache.
func TestRecacheHook_ReadsABypassHostWithTheCacheOff(t *testing.T) {
	originURL, received := stampOrigin(t, http.StatusOK)
	// The recache refuses a private IP; localhost passes that check and still reaches the origin.
	localURL := strings.Replace(originURL, "127.0.0.1", "localhost", 1) + "/old"
	rs, emitter, _ := stampRenderRecacheService(t, hookRenderResponse())
	rs.configManager = &stampConfigManager{hosts: []types.Host{{
		ID:         1,
		Domain:     "localhost",
		Domains:    []string{"localhost"},
		RenderKey:  stampRenderKey,
		Dimensions: map[string]types.Dimension{stampDimension: {ID: 0, Action: types.ActionBypass}},
	}}}
	var page *PageRead
	rs.SetRecacheHook(func(ctx context.Context, renderCtx *edgectx.RenderContext) (bool, error) {
		require.False(t, renderCtx.ResolvedConfig.Bypass.Cache.Enabled)
		read, err := rs.ReadPage(ctx, renderCtx)
		page = read
		return true, err
	})

	require.NoError(t, rs.ProcessRecache(context.Background(), localURL, 1, 0, ""))

	require.NotNil(t, page)
	assert.Equal(t, orchestrator.ServedFromBypass, page.Source)
	assert.Equal(t, http.StatusOK, page.StatusCode())
	assert.Equal(t, stampRenderKey, received().Get(types.HeaderRenderKey), "the origin was fetched")
	assert.Empty(t, emitter.emitted)
	assert.False(t, renderCacheEntry(t, rs, fetchURLContext(t, localURL).URLHash))
}
