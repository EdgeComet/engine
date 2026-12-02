package orchestrator

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
	"go.uber.org/zap"

	"github.com/edgecomet/engine/internal/common/config"
	"github.com/edgecomet/engine/internal/edge/cache"
	"github.com/edgecomet/engine/internal/edge/edgectx"
	"github.com/edgecomet/engine/internal/edge/metrics"
	"github.com/edgecomet/engine/pkg/types"
)

const (
	acceptGzipBr      = "gzip, br"
	acceptGzipRefused = "gzip;q=0, br"
	strongETag        = `"v1"`
	weakETag          = `W/"v1"`
	varyUserAgent     = "User-Agent"
	varyAcceptAndUA   = "User-Agent, Accept-Encoding"
	staleEncoding     = "br"
	staleLength       = "7"
	rangeFirstBytes   = "bytes=0-9"
	servedEncodingFam = pullMetricsNamespace + "_eg_cache_served_encoding_total"
)

func counterValue(t *testing.T, family string, labels map[string]string) float64 {
	t.Helper()

	families, err := prometheus.DefaultGatherer.Gather()
	require.NoError(t, err)
	for _, f := range families {
		if f.GetName() != family {
			continue
		}
		for _, metric := range f.GetMetric() {
			matched := 0
			for _, label := range metric.GetLabel() {
				if labels[label.GetName()] == label.GetValue() {
					matched++
				}
			}
			if matched == len(labels) {
				return metric.GetCounter().GetValue()
			}
		}
	}
	return 0
}

func servedEncodingCount(t *testing.T, path, stored, sent string) float64 {
	t.Helper()
	return counterValue(t, servedEncodingFam, map[string]string{"path": path, "stored": stored, "sent": sent})
}

func gunzipBody(t *testing.T, body []byte) []byte {
	t.Helper()

	zr, err := gzip.NewReader(bytes.NewReader(body))
	require.NoError(t, err)
	decoded, err := io.ReadAll(zr)
	require.NoError(t, err)
	return decoded
}

// writeLocalFile puts stored at the entry's path, as a local copy on this EG.
func (h *pullHarness) writeLocalFile(t *testing.T, entry *cache.CacheMetadata, stored []byte) {
	t.Helper()

	absolutePath, err := h.metadata.GetAbsoluteFilePath(entry.FilePath)
	require.NoError(t, err)
	require.NoError(t, cache.NewFilesystemCache(zap.NewNop()).WriteHTML(absolutePath, stored))
}

func localHit(t *testing.T, serveEncoded bool, algorithm string, urlHash uint64, acceptEncoding string) (*pullHarness, *edgectx.RenderContext, *cache.CacheMetadata, []byte) {
	t.Helper()

	stored, ext := encodePullBody(t, algorithm)
	h := newPullHarnessWith(t, true, nil, pullTestMetrics(), serveEncoded)
	renderCtx := pullModeRenderCtx(urlHash, true)
	if acceptEncoding != "" {
		renderCtx.HTTPCtx.Request.Header.Set(fasthttp.HeaderAcceptEncoding, acceptEncoding)
	}
	entry := h.seedStoredEntry(t, renderCtx, []string{pullSelfEgID}, ext, pullPageBody, stored)
	h.writeLocalFile(t, entry, stored)
	return h, renderCtx, entry, stored
}

func TestServeFromCache_GzipEntryEncodings(t *testing.T) {
	t.Run("gzip client gets the stored bytes", func(t *testing.T) {
		h, renderCtx, entry, stored := localHit(t, true, types.CompressionGzip, 0xd1, acceptGzipBr)
		before := servedEncodingCount(t, metrics.ServedPathHit, types.CompressionGzip, metrics.ServedEncodingGzip)

		result, err := h.ro.serveFromCache(renderCtx, entry)

		require.NoError(t, err)
		resp := &renderCtx.HTTPCtx.Response
		assert.Equal(t, stored, resp.Body())
		assert.Equal(t, pullPageBody, gunzipBody(t, resp.Body()))
		assert.Equal(t, cache.ContentEncodingGzip, string(resp.Header.ContentEncoding()))
		assert.Equal(t, len(stored), resp.Header.ContentLength())
		assert.Equal(t, fasthttp.HeaderAcceptEncoding, string(resp.Header.Peek(fasthttp.HeaderVary)))
		assert.Equal(t, int64(len(pullPageBody)), result.BytesServed, "page_size is the decoded size")
		assert.Equal(t, before+1, servedEncodingCount(t, metrics.ServedPathHit, types.CompressionGzip, metrics.ServedEncodingGzip))
	})

	for _, acceptEncoding := range []string{"", acceptGzipRefused, "identity"} {
		t.Run("identity client "+acceptEncoding+" gets the decoded page with Vary", func(t *testing.T) {
			h, renderCtx, entry, _ := localHit(t, true, types.CompressionGzip, 0xd2, acceptEncoding)
			before := servedEncodingCount(t, metrics.ServedPathHit, types.CompressionGzip, metrics.ServedEncodingIdentity)

			result, err := h.ro.serveFromCache(renderCtx, entry)

			require.NoError(t, err)
			resp := &renderCtx.HTTPCtx.Response
			assert.Equal(t, pullPageBody, resp.Body())
			assert.Empty(t, resp.Header.ContentEncoding())
			assert.Equal(t, len(pullPageBody), resp.Header.ContentLength())
			assert.Equal(t, fasthttp.HeaderAcceptEncoding, string(resp.Header.Peek(fasthttp.HeaderVary)))
			assert.Equal(t, int64(len(pullPageBody)), result.BytesServed)
			assert.Equal(t, before+1, servedEncodingCount(t, metrics.ServedPathHit, types.CompressionGzip, metrics.ServedEncodingIdentity))
		})
	}

	t.Run("serve_encoded off sends identity without Vary", func(t *testing.T) {
		h, renderCtx, entry, _ := localHit(t, false, types.CompressionGzip, 0xd3, acceptGzipBr)

		_, err := h.ro.serveFromCache(renderCtx, entry)

		require.NoError(t, err)
		resp := &renderCtx.HTTPCtx.Response
		assert.Equal(t, pullPageBody, resp.Body())
		assert.Empty(t, resp.Header.ContentEncoding())
		assert.Empty(t, resp.Header.Peek(fasthttp.HeaderVary))
	})

	t.Run("snappy entry is decoded without Vary", func(t *testing.T) {
		h, renderCtx, entry, _ := localHit(t, true, types.CompressionSnappy, 0xd4, acceptGzipBr)
		before := servedEncodingCount(t, metrics.ServedPathHit, types.CompressionSnappy, metrics.ServedEncodingIdentity)

		_, err := h.ro.serveFromCache(renderCtx, entry)

		require.NoError(t, err)
		resp := &renderCtx.HTTPCtx.Response
		assert.Equal(t, pullPageBody, resp.Body())
		assert.Empty(t, resp.Header.ContentEncoding())
		assert.Empty(t, resp.Header.Peek(fasthttp.HeaderVary))
		assert.Equal(t, before+1, servedEncodingCount(t, metrics.ServedPathHit, types.CompressionSnappy, metrics.ServedEncodingIdentity))
	})

	t.Run("a Range request still gets the whole entry with 200", func(t *testing.T) {
		h, renderCtx, entry, stored := localHit(t, true, types.CompressionGzip, 0xd5, acceptGzipBr)
		renderCtx.HTTPCtx.Request.Header.Set(fasthttp.HeaderRange, rangeFirstBytes)

		_, err := h.ro.serveFromCache(renderCtx, entry)

		require.NoError(t, err)
		assert.Equal(t, fasthttp.StatusOK, renderCtx.HTTPCtx.Response.StatusCode())
		assert.Equal(t, stored, renderCtx.HTTPCtx.Response.Body())
	})
}

func TestServeFromCache_StoredSizeMismatch(t *testing.T) {
	t.Run("unchanged metadata is deleted, so a bypass rule can cache the URL again", func(t *testing.T) {
		h, renderCtx, entry, stored := localHit(t, true, types.CompressionGzip, 0xd6, acceptGzipBr)
		h.writeLocalFile(t, entry, stored[:len(stored)-1])
		renderCtx.ResolvedConfig.Bypass.Cache = config.ResolvedBypassCacheConfig{
			Enabled:     true,
			TTL:         pullCacheTTL,
			StatusCodes: []int{fasthttp.StatusOK},
		}
		canSave, _ := h.ro.cacheCoord.CanSaveBypassCache(renderCtx, fasthttp.StatusOK, freshContentType)
		require.False(t, canSave, "a render record blocks the bypass save")
		errorsBefore := decompressionErrorCount(t, types.CompressionGzip)

		result, err := h.ro.serveFromCache(renderCtx, entry)

		require.ErrorIs(t, err, cache.ErrStoredSizeMismatch)
		assert.Nil(t, result)
		assert.Empty(t, renderCtx.HTTPCtx.Response.Body())
		assert.Equal(t, errorsBefore+1, decompressionErrorCount(t, types.CompressionGzip))
		assert.True(t, h.metadataDeleted(t, renderCtx))
		canSave, reason := h.ro.cacheCoord.CanSaveBypassCache(renderCtx, fasthttp.StatusOK, freshContentType)
		assert.True(t, canSave, reason)
	})

	t.Run("a newer save at the same path keeps its metadata", func(t *testing.T) {
		h, renderCtx, entry, _ := localHit(t, true, types.CompressionGzip, 0xd8, acceptGzipBr)
		newerBody := append(append([]byte(nil), pullPageBody...), pullPageBody...)
		newerStored, _, err := cache.Compress(newerBody, types.CompressionGzip)
		require.NoError(t, err)
		require.NotEqual(t, len(newerStored), int(entry.DiskSize))
		newer := *entry
		newer.CreatedAt = entry.CreatedAt.Add(time.Second)
		newer.Size = int64(len(newerBody))
		newer.DiskSize = int64(len(newerStored))
		h.writeLocalFile(t, &newer, newerStored)
		require.NoError(t, h.metadata.StoreMetadata(context.Background(), &newer, renderCtx.CacheKey, 0))

		_, err = h.ro.serveFromCache(renderCtx, entry)

		require.ErrorIs(t, err, cache.ErrStoredSizeMismatch)
		kept, err := h.metadata.GetCacheEntry(context.Background(), renderCtx.CacheKey)
		require.NoError(t, err)
		require.NotNil(t, kept)
		assert.Equal(t, newer.DiskSize, kept.DiskSize)
	})
}

func TestServeFromCache_CorruptGzipOnIdentityBranchDeletesMetadata(t *testing.T) {
	h, renderCtx, entry, stored := localHit(t, true, types.CompressionGzip, 0xd7, "")
	h.writeLocalFile(t, entry, bytes.Repeat([]byte{0xff}, len(stored)))
	errorsBefore := decompressionErrorCount(t, types.CompressionGzip)

	_, err := h.ro.serveFromCache(renderCtx, entry)

	require.ErrorIs(t, err, cache.ErrDecompression)
	assert.Equal(t, errorsBefore+1, decompressionErrorCount(t, types.CompressionGzip))
	assert.True(t, h.metadataDeleted(t, renderCtx))
}

func (h *pullHarness) metadataDeleted(t *testing.T, renderCtx *edgectx.RenderContext) bool {
	t.Helper()

	absent, err := h.metadata.GetCacheEntry(context.Background(), renderCtx.CacheKey)
	require.NoError(t, err)
	return absent == nil
}

func TestPulledEntry_GzipPassThrough(t *testing.T) {
	stored, ext := encodePullBody(t, types.CompressionGzip)

	t.Run("pulled to memory goes out as stored", func(t *testing.T) {
		h := newPullHarnessWith(t, false, stored, pullTestMetrics(), true)
		renderCtx := pullModeRenderCtx(0xe1, false)
		renderCtx.HTTPCtx.Request.Header.Set(fasthttp.HeaderAcceptEncoding, acceptGzipBr)
		entry := h.seedStoredEntry(t, renderCtx, []string{pullHolderA}, ext, pullPageBody, stored)

		result, served := h.ro.tryPullFromRemoteSmartly(renderCtx, entry, false)

		require.True(t, served)
		assert.Equal(t, stored, renderCtx.HTTPCtx.Response.Body())
		assert.Equal(t, cache.ContentEncodingGzip, string(renderCtx.HTTPCtx.Response.Header.ContentEncoding()))
		assert.Equal(t, int64(len(pullPageBody)), result.BytesServed)
	})

	t.Run("pulled and stored goes out as stored", func(t *testing.T) {
		h := newPullHarnessWith(t, true, stored, pullTestMetrics(), true)
		renderCtx := pullModeRenderCtx(0xe2, true)
		renderCtx.HTTPCtx.Request.Header.Set(fasthttp.HeaderAcceptEncoding, acceptGzipBr)
		entry := h.seedStoredEntry(t, renderCtx, []string{pullHolderA}, ext, pullPageBody, stored)

		result, served := h.ro.tryPullFromRemoteSmartly(renderCtx, entry, false)

		require.True(t, served)
		assert.True(t, h.hasLocalFile(t, entry))
		assert.Equal(t, stored, renderCtx.HTTPCtx.Response.Body())
		assert.Equal(t, int64(len(pullPageBody)), result.BytesServed)
	})

	t.Run("a short pulled body is never served", func(t *testing.T) {
		h := newPullHarnessWith(t, false, stored[:len(stored)-1], pullTestMetrics(), true)
		renderCtx := pullModeRenderCtx(0xe3, false)
		renderCtx.HTTPCtx.Request.Header.Set(fasthttp.HeaderAcceptEncoding, acceptGzipBr)
		entry := h.seedStoredEntry(t, renderCtx, []string{pullHolderA}, ext, pullPageBody, stored)
		errorsBefore := decompressionErrorCount(t, types.CompressionGzip)

		result, served := h.ro.tryPullFromRemoteSmartly(renderCtx, entry, false)

		assert.False(t, served)
		assert.Nil(t, result)
		assert.Empty(t, renderCtx.HTTPCtx.Response.Body())
		assert.Equal(t, errorsBefore+1, decompressionErrorCount(t, types.CompressionGzip))
		assert.Equal(t, []string{pullHolderA}, h.storedEgIDs(t, renderCtx))
	})
}

func newHeaderRenderCtx(safeResponse []string) *edgectx.RenderContext {
	return newTestRenderContext(&config.ResolvedConfig{SafeResponseHeaders: safeResponse})
}

func gzipCacheEntry(headers map[string][]string) *cache.CacheMetadata {
	return &cache.CacheMetadata{
		Source:     cache.SourceRender,
		StatusCode: fasthttp.StatusOK,
		Headers:    headers,
	}
}

func encodedResponse(body []byte) *cache.CacheResponse {
	return &cache.CacheResponse{Variant: cache.Variant{
		Body:               body,
		ContentEncoding:    cache.ContentEncodingGzip,
		VaryAcceptEncoding: true,
	}}
}

func identityVaryResponse(body []byte) *cache.CacheResponse {
	return &cache.CacheResponse{Variant: cache.Variant{Body: body, VaryAcceptEncoding: true}}
}

func TestWriteCacheResponse_EncodingHeaders(t *testing.T) {
	rw := NewResponseWriter()
	body := []byte("gzip-bytes")

	t.Run("an existing Vary gets Accept-Encoding appended", func(t *testing.T) {
		renderCtx := newHeaderRenderCtx([]string{fasthttp.HeaderVary})
		entry := gzipCacheEntry(map[string][]string{"vary": {varyUserAgent}})

		require.NoError(t, rw.WriteCacheResponse(renderCtx, entry, encodedResponse(body)))

		assert.Equal(t, [][]byte{[]byte(varyAcceptAndUA)}, renderCtx.HTTPCtx.Response.Header.PeekAll(fasthttp.HeaderVary))
	})

	t.Run("Vary lines are combined into one", func(t *testing.T) {
		renderCtx := newHeaderRenderCtx([]string{fasthttp.HeaderVary})
		entry := gzipCacheEntry(map[string][]string{fasthttp.HeaderVary: {"Origin", "", varyUserAgent}})

		require.NoError(t, rw.WriteCacheResponse(renderCtx, entry, identityVaryResponse(body)))

		assert.Equal(t, [][]byte{[]byte("Origin, " + varyAcceptAndUA)}, renderCtx.HTTPCtx.Response.Header.PeekAll(fasthttp.HeaderVary))
	})

	for _, existing := range []string{"accept-encoding", "User-Agent, Accept-Encoding", "*"} {
		t.Run("Vary "+existing+" is kept as it is", func(t *testing.T) {
			renderCtx := newHeaderRenderCtx([]string{fasthttp.HeaderVary})
			entry := gzipCacheEntry(map[string][]string{fasthttp.HeaderVary: {existing}})

			require.NoError(t, rw.WriteCacheResponse(renderCtx, entry, encodedResponse(body)))

			assert.Equal(t, [][]byte{[]byte(existing)}, renderCtx.HTTPCtx.Response.Header.PeekAll(fasthttp.HeaderVary))
		})
	}

	t.Run("a strong ETag is weakened on the encoded body only", func(t *testing.T) {
		encodedCtx := newHeaderRenderCtx([]string{fasthttp.HeaderETag})
		require.NoError(t, rw.WriteCacheResponse(encodedCtx, gzipCacheEntry(map[string][]string{fasthttp.HeaderETag: {strongETag}}), encodedResponse(body)))
		assert.Equal(t, weakETag, string(encodedCtx.HTTPCtx.Response.Header.Peek(fasthttp.HeaderETag)))

		identityCtx := newHeaderRenderCtx([]string{fasthttp.HeaderETag})
		require.NoError(t, rw.WriteCacheResponse(identityCtx, gzipCacheEntry(map[string][]string{fasthttp.HeaderETag: {strongETag}}), identityVaryResponse(body)))
		assert.Equal(t, strongETag, string(identityCtx.HTTPCtx.Response.Header.Peek(fasthttp.HeaderETag)))
	})

	t.Run("a weak ETag stays as it is", func(t *testing.T) {
		renderCtx := newHeaderRenderCtx([]string{fasthttp.HeaderETag})
		require.NoError(t, rw.WriteCacheResponse(renderCtx, gzipCacheEntry(map[string][]string{fasthttp.HeaderETag: {weakETag}}), encodedResponse(body)))
		assert.Equal(t, weakETag, string(renderCtx.HTTPCtx.Response.Header.Peek(fasthttp.HeaderETag)))
	})

	t.Run("a cached Content-Encoding is replaced only on the encoded body", func(t *testing.T) {
		safe := []string{fasthttp.HeaderContentEncoding, fasthttp.HeaderContentLength}
		cached := map[string][]string{
			"content-encoding": {staleEncoding},
			"content-length":   {staleLength},
		}

		identityCtx := newHeaderRenderCtx(safe)
		require.NoError(t, rw.WriteCacheResponse(identityCtx, gzipCacheEntry(cached), identityVaryResponse(body)))
		assert.Equal(t, staleEncoding, string(identityCtx.HTTPCtx.Response.Header.ContentEncoding()))
		assert.Equal(t, len(body), identityCtx.HTTPCtx.Response.Header.ContentLength())

		encodedCtx := newHeaderRenderCtx(safe)
		require.NoError(t, rw.WriteCacheResponse(encodedCtx, gzipCacheEntry(cached), encodedResponse(body)))
		assert.Equal(t, [][]byte{[]byte(cache.ContentEncodingGzip)}, encodedCtx.HTTPCtx.Response.Header.PeekAll(fasthttp.HeaderContentEncoding))
		assert.Equal(t, len(body), encodedCtx.HTTPCtx.Response.Header.ContentLength())

		rawFile := t.TempDir() + "/raw.html"
		require.NoError(t, os.WriteFile(rawFile, body, 0o644))
		fileCtx := newHeaderRenderCtx(safe)
		require.NoError(t, rw.WriteCacheResponse(fileCtx, gzipCacheEntry(cached), &cache.CacheResponse{FilePath: rawFile}))
		assert.Equal(t, staleEncoding, string(fileCtx.HTTPCtx.Response.Header.ContentEncoding()))
		assert.Empty(t, fileCtx.HTTPCtx.Response.Header.Peek(fasthttp.HeaderVary))
	})

	t.Run("HEAD keeps the encoded variant's headers and length without a body", func(t *testing.T) {
		renderCtx := newHeaderRenderCtx(nil)
		renderCtx.HTTPCtx.Request.Header.SetMethod(fasthttp.MethodHead)
		require.NoError(t, rw.WriteCacheResponse(renderCtx, gzipCacheEntry(nil), encodedResponse(body)))
		renderCtx.HTTPCtx.Response.SkipBody = true

		var wire bytes.Buffer
		writer := bufio.NewWriter(&wire)
		require.NoError(t, renderCtx.HTTPCtx.Response.Write(writer))
		require.NoError(t, writer.Flush())

		var parsed fasthttp.Response
		parsed.SkipBody = true
		require.NoError(t, parsed.Read(bufio.NewReader(&wire)))
		assert.Equal(t, len(body), parsed.Header.ContentLength())
		assert.Equal(t, cache.ContentEncodingGzip, string(parsed.Header.ContentEncoding()))
		assert.Equal(t, fasthttp.HeaderAcceptEncoding, string(parsed.Header.Peek(fasthttp.HeaderVary)))
		assert.Empty(t, parsed.Body())
	})
}
