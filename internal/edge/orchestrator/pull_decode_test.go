package orchestrator

import (
	"bytes"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/edgecomet/engine/internal/edge/cache"
	"github.com/edgecomet/engine/internal/edge/edgectx"
	"github.com/edgecomet/engine/internal/edge/metrics"
	"github.com/edgecomet/engine/pkg/types"
)

// The collector registers on the default registry, so the test binary builds only one.
const pullMetricsNamespace = "orchestrator_pull_test"

var (
	pullMetricsOnce      sync.Once
	pullMetricsCollector *metrics.MetricsCollector
)

func pullTestMetrics() *metrics.MetricsCollector {
	pullMetricsOnce.Do(func() {
		pullMetricsCollector = metrics.NewMetricsCollector(pullMetricsNamespace, zap.NewNop())
	})
	return pullMetricsCollector
}

func decompressionErrorCount(t *testing.T, algorithm string) float64 {
	t.Helper()

	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	for _, family := range families {
		if family.GetName() != pullMetricsNamespace+"_cache_decompression_errors_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "algorithm" && label.GetValue() == algorithm {
					return metric.GetCounter().GetValue()
				}
			}
		}
	}
	return 0
}

var pullPageBody = []byte(strings.Repeat("<p>a page body well above the compression threshold</p>\n", 60))

func encodePullBody(t *testing.T, algorithm string) ([]byte, string) {
	t.Helper()

	stored, ext, err := cache.Compress(pullPageBody, algorithm)
	require.NoError(t, err)
	require.NotEmpty(t, ext)
	require.Less(t, len(stored), len(pullPageBody))
	return stored, ext
}

func (h *pullHarness) storedFile(t *testing.T, entry *cache.CacheMetadata) []byte {
	t.Helper()

	absolutePath, err := h.metadata.GetAbsoluteFilePath(entry.FilePath)
	require.NoError(t, err)
	content, err := os.ReadFile(absolutePath)
	require.NoError(t, err)
	return content
}

func pullModeRenderCtx(urlHash uint64, replicateOnPull bool) *edgectx.RenderContext {
	renderCtx := pullRenderCtx(urlHash)
	renderCtx.ResolvedConfig.Sharding.ReplicateOnPull = replicateOnPull
	return renderCtx
}

func TestPulledEntry_PageSizeIsDecodedSize(t *testing.T) {
	stored, ext := encodePullBody(t, types.CompressionGzip)

	t.Run("pulled to memory by a non-target", func(t *testing.T) {
		h := newPullHarnessServing(t, false, stored, nil)
		renderCtx := pullModeRenderCtx(0xb1, true)
		entry := h.seedStoredEntry(t, renderCtx, []string{pullHolderA}, ext, pullPageBody, stored)

		result, served := h.ro.tryPullFromRemoteSmartly(renderCtx, entry, false)

		require.True(t, served)
		assert.Equal(t, pullPageBody, renderCtx.HTTPCtx.Response.Body())
		assert.Equal(t, int64(len(pullPageBody)), result.BytesServed)
		assert.False(t, h.hasLocalFile(t, entry))
	})

	t.Run("pulled to memory in proxy mode", func(t *testing.T) {
		h := newPullHarnessServing(t, true, stored, nil)
		renderCtx := pullModeRenderCtx(0xb2, false)
		entry := h.seedStoredEntry(t, renderCtx, []string{pullHolderA}, ext, pullPageBody, stored)

		result, served := h.ro.tryPullFromRemoteSmartly(renderCtx, entry, false)

		require.True(t, served)
		assert.Equal(t, pullPageBody, renderCtx.HTTPCtx.Response.Body())
		assert.Equal(t, int64(len(pullPageBody)), result.BytesServed)
		assert.False(t, h.hasLocalFile(t, entry))
	})

	t.Run("pulled and stored by a target", func(t *testing.T) {
		h := newPullHarnessServing(t, true, stored, nil)
		renderCtx := pullModeRenderCtx(0xb3, true)
		entry := h.seedStoredEntry(t, renderCtx, []string{pullHolderA}, ext, pullPageBody, stored)

		result, served := h.ro.tryPullFromRemoteSmartly(renderCtx, entry, false)

		require.True(t, served)
		assert.Equal(t, pullPageBody, renderCtx.HTTPCtx.Response.Body())
		assert.Equal(t, int64(len(pullPageBody)), result.BytesServed)
		assert.Equal(t, stored, h.storedFile(t, entry), "the stored copy keeps the peer's bytes")
	})

	t.Run("local hit", func(t *testing.T) {
		h := newPullHarnessServing(t, true, stored, nil)
		renderCtx := pullModeRenderCtx(0xb4, true)
		entry := h.seedStoredEntry(t, renderCtx, []string{pullSelfEgID}, ext, pullPageBody, stored)
		absolutePath, err := h.metadata.GetAbsoluteFilePath(entry.FilePath)
		require.NoError(t, err)
		require.NoError(t, cache.NewFilesystemCache(zap.NewNop()).WriteHTML(absolutePath, stored))

		result, err := h.ro.serveFromCache(renderCtx, entry)

		require.NoError(t, err)
		assert.Equal(t, pullPageBody, renderCtx.HTTPCtx.Response.Body())
		assert.Equal(t, int64(len(pullPageBody)), result.BytesServed)
	})
}

func TestPulledEntry_CorruptBytesAreNeverServed(t *testing.T) {
	for _, algorithm := range []string{types.CompressionGzip, types.CompressionSnappy, types.CompressionLZ4} {
		for _, replicateOnPull := range []bool{true, false} {
			name := algorithm + "/proxy mode"
			if replicateOnPull {
				name = algorithm + "/non-target"
			}
			t.Run(name, func(t *testing.T) {
				valid, ext := encodePullBody(t, algorithm)
				corrupt := bytes.Repeat([]byte{0xff}, len(valid))

				h := newPullHarnessServing(t, false, corrupt, pullTestMetrics())
				renderCtx := pullModeRenderCtx(0xc1, replicateOnPull)
				entry := h.seedStoredEntry(t, renderCtx, []string{pullHolderA}, ext, pullPageBody, valid)
				errorsBefore := decompressionErrorCount(t, algorithm)

				result, served := h.ro.tryPullFromRemoteSmartly(renderCtx, entry, false)

				assert.False(t, served)
				assert.Nil(t, result)
				assert.Empty(t, renderCtx.HTTPCtx.Response.Body())
				assert.Equal(t, errorsBefore+1, decompressionErrorCount(t, algorithm))
				assert.False(t, h.hasLocalFile(t, entry))
				assert.Equal(t, []string{pullHolderA}, h.storedEgIDs(t, renderCtx), "a failed decode leaves the metadata alone")
			})
		}
	}
}
