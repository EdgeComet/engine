package orchestrator

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
	"go.uber.org/zap"

	"github.com/edgecomet/engine/internal/common/config"
	customredis "github.com/edgecomet/engine/internal/common/redis"
	"github.com/edgecomet/engine/internal/edge/cache"
	"github.com/edgecomet/engine/internal/edge/edgectx"
	"github.com/edgecomet/engine/internal/edge/metrics"
	"github.com/edgecomet/engine/internal/edge/sharding"
	"github.com/edgecomet/engine/pkg/types"
)

const (
	pullSelfEgID          = "eg-c"
	pullHolderA           = "eg-a"
	pullHolderB           = "eg-b"
	pullReplicationFactor = 2
	pullCacheTTL          = time.Hour
)

var pullContent = []byte("<html><body>pulled from a peer</body></html>")

// pullShardingManager is a sharding-enabled EG whose peers are all healthy and always answer a
// pull with content. isTarget is what hash distribution says about this EG.
type pullShardingManager struct {
	isTarget bool
	content  []byte
}

func (s *pullShardingManager) IsEnabled() bool { return true }
func (s *pullShardingManager) ComputeTargets(context.Context, *types.CacheKey) ([]string, error) {
	return nil, nil
}
func (s *pullShardingManager) IsTargetForCache(context.Context, *types.CacheKey) (bool, error) {
	return s.isTarget, nil
}
func (s *pullShardingManager) PushToTargets(context.Context, *types.CacheKey, []byte, *cache.CacheMetadata, []string, string) ([]string, error) {
	return nil, nil
}
func (s *pullShardingManager) PullFromRemote(context.Context, *types.CacheKey, []string) ([]byte, error) {
	return s.content, nil
}
func (s *pullShardingManager) GetEgID() string                  { return pullSelfEgID }
func (s *pullShardingManager) GetReplicationFactor() int        { return pullReplicationFactor }
func (s *pullShardingManager) GetInterEgTimeout() time.Duration { return time.Second }
func (s *pullShardingManager) GetHealthyEGs(context.Context) ([]sharding.EGInfo, error) {
	return []sharding.EGInfo{{EgID: pullHolderA}, {EgID: pullHolderB}, {EgID: pullSelfEgID}}, nil
}

type pullHarness struct {
	ro       *RenderOrchestrator
	metadata *cache.MetadataStore
}

func newPullHarness(t *testing.T, isTarget bool) *pullHarness {
	t.Helper()
	return newPullHarnessServing(t, isTarget, pullContent, nil)
}

// newPullHarnessServing builds a harness whose peers answer every pull with content.
func newPullHarnessServing(t *testing.T, isTarget bool, content []byte, metricsCollector *metrics.MetricsCollector) *pullHarness {
	t.Helper()
	return newPullHarnessWith(t, isTarget, content, metricsCollector, false)
}

// newPullHarnessWith is newPullHarnessServing with storage.serve_encoded set to serveEncoded.
func newPullHarnessWith(t *testing.T, isTarget bool, content []byte, metricsCollector *metrics.MetricsCollector, serveEncoded bool) *pullHarness {
	t.Helper()

	mr, err := miniredis.Run()
	require.NoError(t, err)
	t.Cleanup(mr.Close)

	logger := zap.NewNop()
	redisClient, err := customredis.NewClient(&config.RedisConfig{Addr: mr.Addr()}, logger)
	require.NoError(t, err)

	metadataStore := cache.NewMetadataStore(redisClient, customredis.NewKeyGenerator(), t.TempDir(), logger)
	fsCache := cache.NewFilesystemCache(logger)
	cacheService := cache.NewCacheService(metadataStore, fsCache, logger)

	return &pullHarness{
		ro: &RenderOrchestrator{
			cacheCoord: NewCacheCoordinator(metadataStore, fsCache, cacheService,
				&pullShardingManager{isTarget: isTarget, content: content}, metricsCollector, serveEncoded, logger),
			responseWriter: NewResponseWriter(),
			logger:         logger,
		},
		metadata: metadataStore,
	}
}

// seedEntry stores a fresh render entry that eg_ids says lives on egIDs. No file is written:
// this EG has no local copy until a pull stores one.
func (h *pullHarness) seedEntry(t *testing.T, renderCtx *edgectx.RenderContext, egIDs []string) *cache.CacheMetadata {
	t.Helper()
	return h.seedStoredEntry(t, renderCtx, egIDs, "", pullContent, pullContent)
}

// seedStoredEntry is seedEntry for a body kept on disk as stored, under the extension ext.
func (h *pullHarness) seedStoredEntry(t *testing.T, renderCtx *edgectx.RenderContext, egIDs []string, ext string, body, stored []byte) *cache.CacheMetadata {
	t.Helper()

	now := time.Now().UTC()
	expiresAt := now.Add(pullCacheTTL)
	entry := &cache.CacheMetadata{
		Key:        renderCtx.CacheKey.String(),
		URL:        renderCtx.TargetURL,
		FilePath:   h.metadata.GenerateFilePath(renderCtx.CacheKey, expiresAt) + ext,
		HostID:     renderCtx.Host.ID,
		Dimension:  renderCtx.Dimension,
		CreatedAt:  now,
		ExpiresAt:  expiresAt,
		Size:       int64(len(body)),
		DiskSize:   int64(len(stored)),
		Source:     cache.SourceRender,
		StatusCode: fasthttp.StatusOK,
		EgIDs:      egIDs,
	}
	require.NoError(t, h.metadata.StoreMetadata(context.Background(), entry, renderCtx.CacheKey, 0))
	return entry
}

func (h *pullHarness) hasLocalFile(t *testing.T, entry *cache.CacheMetadata) bool {
	t.Helper()

	absolutePath, err := h.metadata.GetAbsoluteFilePath(entry.FilePath)
	require.NoError(t, err)
	_, err = os.Stat(absolutePath)
	if os.IsNotExist(err) {
		return false
	}
	require.NoError(t, err)
	return true
}

func (h *pullHarness) storedEgIDs(t *testing.T, renderCtx *edgectx.RenderContext) []string {
	t.Helper()

	entry, err := h.metadata.GetCacheEntry(context.Background(), renderCtx.CacheKey)
	require.NoError(t, err)
	require.NotNil(t, entry)
	return entry.EgIDs
}

func pullRenderCtx(urlHash uint64) *edgectx.RenderContext {
	renderCtx := overrideRenderCtx(&types.CacheKey{HostID: 1, DimensionID: 1, URLHash: urlHash})
	renderCtx.ResolvedConfig.Sharding = config.ResolvedShardingConfig{
		Enabled:           true,
		ReplicationFactor: pullReplicationFactor,
		PushOnRender:      true,
		ReplicateOnPull:   true,
	}
	return renderCtx
}

func TestTryPullFromRemoteSmartly_StoresOnlyListedCopies(t *testing.T) {
	t.Run("target left out of a full eg_ids serves from memory and writes no file", func(t *testing.T) {
		h := newPullHarness(t, true)
		renderCtx := pullRenderCtx(0xa1)
		entry := h.seedEntry(t, renderCtx, []string{pullHolderA, pullHolderB})

		result, served := h.ro.tryPullFromRemoteSmartly(renderCtx, entry, false)

		require.True(t, served)
		assert.Equal(t, fasthttp.StatusOK, result.StatusCode)
		assert.Equal(t, pullContent, renderCtx.HTTPCtx.Response.Body())
		assert.False(t, h.hasLocalFile(t, entry), "a copy eg_ids cannot list must not be written")
		assert.ElementsMatch(t, []string{pullHolderA, pullHolderB}, h.storedEgIDs(t, renderCtx))
	})

	t.Run("target of an under-replicated entry stores and registers its copy", func(t *testing.T) {
		h := newPullHarness(t, true)
		renderCtx := pullRenderCtx(0xa2)
		entry := h.seedEntry(t, renderCtx, []string{pullHolderA})

		_, served := h.ro.tryPullFromRemoteSmartly(renderCtx, entry, false)

		require.True(t, served)
		assert.True(t, h.hasLocalFile(t, entry))
		assert.ElementsMatch(t, []string{pullHolderA, pullSelfEgID}, h.storedEgIDs(t, renderCtx))
	})

	t.Run("listed target restores its missing file without growing eg_ids", func(t *testing.T) {
		h := newPullHarness(t, true)
		renderCtx := pullRenderCtx(0xa3)
		entry := h.seedEntry(t, renderCtx, []string{pullHolderA, pullSelfEgID})

		_, served := h.ro.tryPullFromRemoteSmartly(renderCtx, entry, false)

		require.True(t, served)
		assert.True(t, h.hasLocalFile(t, entry))
		assert.ElementsMatch(t, []string{pullHolderA, pullSelfEgID}, h.storedEgIDs(t, renderCtx))
	})

	t.Run("non-target never stores, even when under-replicated", func(t *testing.T) {
		h := newPullHarness(t, false)
		renderCtx := pullRenderCtx(0xa4)
		entry := h.seedEntry(t, renderCtx, []string{pullHolderA})

		_, served := h.ro.tryPullFromRemoteSmartly(renderCtx, entry, false)

		require.True(t, served)
		assert.Equal(t, pullContent, renderCtx.HTTPCtx.Response.Body())
		assert.False(t, h.hasLocalFile(t, entry))
		assert.Equal(t, []string{pullHolderA}, h.storedEgIDs(t, renderCtx))
	})
}
