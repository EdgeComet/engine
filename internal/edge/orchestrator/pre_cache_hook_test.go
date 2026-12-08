package orchestrator

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/edgecomet/engine/internal/common/config"
	customredis "github.com/edgecomet/engine/internal/common/redis"
	"github.com/edgecomet/engine/internal/edge/cache"
	"github.com/edgecomet/engine/internal/edge/edgectx"
	"github.com/edgecomet/engine/pkg/types"
)

const (
	preCacheTarget = "https://example.com/new"
	preCacheRuleID = uint32(2_000_000_012)

	// shortRequestBudget is below preRenderHookTimeout: a hook context that is not the request's
	// own ends later than the request.
	shortRequestBudget = time.Second
	deadlineSlack      = time.Second / 2
)

func preCacheRedirect(context.Context, *edgectx.RenderContext) (*PreRenderDecision, error) {
	return &PreRenderDecision{
		Handled:    true,
		StatusCode: http.StatusMovedPermanently,
		Location:   preCacheTarget,
		RuleIDs:    []uint32{preCacheRuleID},
	}, nil
}

// preCacheContext is a request for a host whose action is the given one, with a cache TTL so a
// cache write would happen if anything wrote.
func preCacheContext(t *testing.T, action types.URLRuleAction) *edgectx.RenderContext {
	t.Helper()

	return preCacheContextWithin(t, action, stampRequestTTL)
}

func preCacheContextWithin(t *testing.T, action types.URLRuleAction, budget time.Duration) *edgectx.RenderContext {
	t.Helper()

	renderCtx := stampRenderContextWithin(t, "https://example.com/old", budget)
	renderCtx.ResolvedConfig.Action = action
	renderCtx.ResolvedConfig.Cache = config.ResolvedCacheConfig{TTL: time.Hour, StatusCodes: []int{http.StatusOK, http.StatusNotFound}}
	renderCtx.LockKey = customredis.NewKeyGenerator().GenerateLockKey(renderCtx.CacheKey)
	return renderCtx
}

// storeFreshRenderEntry writes a fresh metadata-only render entry, which both actions serve on the
// early cache hit.
func (h *stampHarness) storeFreshRenderEntry(t *testing.T, renderCtx *edgectx.RenderContext) {
	t.Helper()

	entry := &cache.CacheMetadata{
		Key:        renderCtx.CacheKey.String(),
		URL:        renderCtx.TargetURL,
		HostID:     renderCtx.Host.ID,
		Dimension:  renderCtx.Dimension,
		CreatedAt:  time.Now().UTC().Add(-time.Minute),
		ExpiresAt:  time.Now().UTC().Add(time.Hour),
		Source:     cache.SourceRender,
		StatusCode: http.StatusNotFound,
		EgIDs:      []string{"eg-test"},
	}
	require.NoError(t, h.metadata.StoreMetadata(context.Background(), entry, renderCtx.CacheKey, time.Hour))
}

func (h *stampHarness) cacheEntry(t *testing.T, renderCtx *edgectx.RenderContext) *cache.CacheMetadata {
	t.Helper()

	entry, _ := h.ro.cacheCoord.LookupCacheRaw(renderCtx)
	return entry
}

func TestPreCacheHook_AnswersBeforeTheCacheLookup(t *testing.T) {
	for _, action := range []types.URLRuleAction{types.ActionRender, types.ActionBypass} {
		t.Run(string(action), func(t *testing.T) {
			h := newStampHarness(t)
			renderCtx := preCacheContext(t, action)
			h.storeFreshRenderEntry(t, renderCtx)
			before := h.cacheEntry(t, renderCtx)
			require.NotNil(t, before)
			h.ro.SetPreCacheHook(preCacheRedirect)

			result, err := h.ro.ProcessRenderRequest(renderCtx)
			require.NoError(t, err)

			assert.Equal(t, ServedFromBypass, result.Source)
			assert.Equal(t, http.StatusMovedPermanently, result.StatusCode)
			assert.Equal(t, preCacheTarget, result.RedirectTo)
			assert.Equal(t, []uint32{preCacheRuleID}, result.RuleIDs)
			assert.Nil(t, result.PageSEO)
			assert.Equal(t, http.StatusMovedPermanently, renderCtx.HTTPCtx.Response.StatusCode())
			assert.Equal(t, preCacheTarget, string(renderCtx.HTTPCtx.Response.Header.Peek("Location")))
			assert.Equal(t, before, h.cacheEntry(t, renderCtx), "the cached entry is left as it was")
		})
	}
}

func TestPreCacheHook_WritesNoCacheEntry(t *testing.T) {
	h := newStampHarness(t)
	renderCtx := preCacheContext(t, types.ActionRender)
	h.ro.SetPreCacheHook(func(context.Context, *edgectx.RenderContext) (*PreRenderDecision, error) {
		return &PreRenderDecision{Handled: true, StatusCode: http.StatusGone, RuleIDs: []uint32{preCacheRuleID}}, nil
	})

	result, err := h.ro.ProcessRenderRequest(renderCtx)
	require.NoError(t, err)

	assert.Equal(t, http.StatusGone, result.StatusCode)
	assert.Empty(t, result.RedirectTo)
	assert.Nil(t, h.cacheEntry(t, renderCtx))
	assert.Empty(t, h.mr.Keys(), "no lock and no metadata were written")
}

func TestPreCacheHook_FailuresServeAsUsual(t *testing.T) {
	cases := map[string]PreRenderHook{
		"no hook": nil,
		"declines": func(context.Context, *edgectx.RenderContext) (*PreRenderDecision, error) {
			return nil, nil
		},
		"error": func(context.Context, *edgectx.RenderContext) (*PreRenderDecision, error) {
			return nil, errors.New("lookup failed")
		},
		"panic": func(context.Context, *edgectx.RenderContext) (*PreRenderDecision, error) {
			var missing *types.Host
			_ = missing.Domain
			return nil, nil
		},
		"bad status": func(context.Context, *edgectx.RenderContext) (*PreRenderDecision, error) {
			return &PreRenderDecision{Handled: true, StatusCode: http.StatusOK}, nil
		},
	}

	for name, hook := range cases {
		t.Run(name, func(t *testing.T) {
			h := newStampHarness(t)
			renderCtx := preCacheContext(t, types.ActionRender)
			h.storeFreshRenderEntry(t, renderCtx)
			h.ro.SetPreCacheHook(hook)

			result, err := h.ro.ProcessRenderRequest(renderCtx)
			require.NoError(t, err)

			assert.Equal(t, ServedFromCache, result.Source)
			assert.Equal(t, http.StatusNotFound, result.StatusCode)
			assert.Empty(t, result.RuleIDs)
		})
	}
}

// The hook runs within the request's own budget, not a fresh one.
func TestPreCacheHook_ContextHasTheRequestDeadline(t *testing.T) {
	require.Less(t, shortRequestBudget, preRenderHookTimeout)

	h := newStampHarness(t)
	renderCtx := preCacheContextWithin(t, types.ActionRender, shortRequestBudget)
	h.storeFreshRenderEntry(t, renderCtx)
	requestDeadline := time.Now().Add(renderCtx.TimeRemaining())

	var deadline time.Time
	hasDeadline := false
	h.ro.SetPreCacheHook(func(ctx context.Context, _ *edgectx.RenderContext) (*PreRenderDecision, error) {
		deadline, hasDeadline = ctx.Deadline()
		return nil, nil
	})

	_, err := h.ro.ProcessRenderRequest(renderCtx)
	require.NoError(t, err)

	require.True(t, hasDeadline, "the hook ran with a deadline")
	assert.WithinDuration(t, requestDeadline, deadline, deadlineSlack)
}

// With both slots set, a URL the pre-cache hook declines still reaches the pre-render slot, whose
// answer is cached and reported as a render.
func TestPreCacheHook_PreRenderSlotUnchanged(t *testing.T) {
	h := newStampHarness(t)
	renderCtx := preCacheContext(t, types.ActionRender)

	preCacheAsked := false
	h.ro.SetPreCacheHook(func(context.Context, *edgectx.RenderContext) (*PreRenderDecision, error) {
		preCacheAsked = true
		return nil, nil
	})
	h.ro.SetPreRenderHook(func(context.Context, *edgectx.RenderContext) (*PreRenderDecision, error) {
		return &PreRenderDecision{Handled: true, StatusCode: http.StatusNotFound}, nil
	})

	result, err := h.ro.ProcessRenderRequest(renderCtx)
	require.NoError(t, err)

	assert.True(t, preCacheAsked)
	assert.Equal(t, ServedFromRender, result.Source)
	assert.Equal(t, http.StatusNotFound, result.StatusCode)
	entry := h.cacheEntry(t, renderCtx)
	require.NotNil(t, entry, "the pre-render answer is cached")
	assert.Equal(t, http.StatusNotFound, entry.StatusCode)
	assert.Equal(t, cache.SourceRender, entry.Source)
}

func TestPreRenderDecision_AsProcessedContentCarriesRuleIDs(t *testing.T) {
	decision := &PreRenderDecision{Handled: true, StatusCode: http.StatusGone, RuleIDs: []uint32{preCacheRuleID}}

	assert.Equal(t, []uint32{preCacheRuleID}, decision.AsProcessedContent().RuleIDs)
}
