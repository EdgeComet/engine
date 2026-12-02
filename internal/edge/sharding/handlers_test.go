package sharding

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/valyala/fasthttp"
	"go.uber.org/zap"

	"github.com/edgecomet/engine/internal/common/config"
	"github.com/edgecomet/engine/internal/common/redis"
	"github.com/edgecomet/engine/internal/edge/cache"
	"github.com/edgecomet/engine/internal/edge/internal_server"
	"github.com/edgecomet/engine/pkg/types"
)

const pullTestTTL = time.Hour

type pullEndpoint struct {
	baseURL  string
	metadata *cache.MetadataStore
	fsCache  *cache.FilesystemCache
}

func startPullEndpoint(t *testing.T) *pullEndpoint {
	t.Helper()

	mr, err := miniredis.Run()
	require.NoError(t, err)
	t.Cleanup(mr.Close)

	logger := zap.NewNop()
	redisClient, err := redis.NewClient(&config.RedisConfig{Addr: mr.Addr()}, logger)
	require.NoError(t, err)

	metadataStore := cache.NewMetadataStore(redisClient, redis.NewKeyGenerator(), t.TempDir(), logger)
	fsCache := cache.NewFilesystemCache(logger)
	m := &Manager{
		egID:         "eg-pull-test",
		cacheService: cache.NewCacheService(metadataStore, fsCache, logger),
		logger:       logger,
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := &fasthttp.Server{Handler: m.handlePull}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Shutdown() })

	return &pullEndpoint{baseURL: "http://" + ln.Addr().String(), metadata: metadataStore, fsCache: fsCache}
}

// storeEntry writes stored under the metadata of a fresh entry and returns its absolute file path.
func (p *pullEndpoint) storeEntry(t *testing.T, urlHash uint64, ext string, body, stored []byte) (*types.CacheKey, string) {
	t.Helper()

	cacheKey := &types.CacheKey{HostID: 1, DimensionID: 1, URLHash: urlHash}
	now := time.Now().UTC()
	expiresAt := now.Add(pullTestTTL)
	entry := &cache.CacheMetadata{
		Key:        cacheKey.String(),
		FilePath:   p.metadata.GenerateFilePath(cacheKey, expiresAt) + ext,
		CreatedAt:  now,
		ExpiresAt:  expiresAt,
		Size:       int64(len(body)),
		DiskSize:   int64(len(stored)),
		Source:     cache.SourceRender,
		StatusCode: fasthttp.StatusOK,
	}
	require.NoError(t, p.metadata.StoreMetadata(context.Background(), entry, cacheKey, 0))

	absolutePath, err := p.metadata.GetAbsoluteFilePath(entry.FilePath)
	require.NoError(t, err)
	require.NoError(t, p.fsCache.WriteHTML(absolutePath, stored))
	return cacheKey, absolutePath
}

// net/http's default transport asks for gzip and decodes it silently, so equal bytes alone prove nothing.
func TestHandlePull_SendsStoredBytesWhateverTheClientAccepts(t *testing.T) {
	page := []byte(strings.Repeat("<div class=\"row\">repetitive markup compresses well</div>\n", 200))
	small := []byte(strings.Repeat("a", types.CompressionMinSize-1))
	gzipped, gzipExt, err := cache.Compress(page, types.CompressionGzip)
	require.NoError(t, err)
	snappied, snappyExt, err := cache.Compress(page, types.CompressionSnappy)
	require.NoError(t, err)

	tests := []struct {
		name   string
		ext    string
		body   []byte
		stored []byte
	}{
		{"gzip entry", gzipExt, page, gzipped},
		{"snappy entry", snappyExt, page, snappied},
		{"raw entry under the compression threshold", "", small, small},
	}

	for i, tt := range tests {
		for _, acceptEncoding := range []string{"", "gzip, deflate, br, zstd"} {
			t.Run(tt.name+"/accept-encoding "+acceptEncoding, func(t *testing.T) {
				p := startPullEndpoint(t)
				cacheKey, absolutePath := p.storeEntry(t, uint64(i+1), tt.ext, tt.body, tt.stored)

				query := url.Values{"cache_key": {cacheKey.String()}}
				req, err := http.NewRequest(http.MethodGet, p.baseURL+internal_server.PathCachePull+"?"+query.Encode(), nil)
				require.NoError(t, err)
				if acceptEncoding != "" {
					req.Header.Set("Accept-Encoding", acceptEncoding)
				}

				resp, err := http.DefaultClient.Do(req)
				require.NoError(t, err)
				defer resp.Body.Close()
				received, err := io.ReadAll(resp.Body)
				require.NoError(t, err)

				assert.Equal(t, http.StatusOK, resp.StatusCode)
				assert.Empty(t, resp.Header.Get("Content-Encoding"))
				assert.False(t, resp.Uncompressed, "the transport had to decode the answer")
				assert.True(t, bytes.Equal(tt.stored, received), "pulled bytes differ from the stored file")
				assert.NotEmpty(t, resp.Header.Get("X-Shard-Metadata"))

				sidecars, err := filepath.Glob(absolutePath + ".fasthttp.*")
				require.NoError(t, err)
				assert.Empty(t, sidecars)
			})
		}
	}
}

func TestHandlePull_MissingFileIsNotFound(t *testing.T) {
	p := startPullEndpoint(t)
	cacheKey, absolutePath := p.storeEntry(t, 1, "", []byte("<html></html>"), []byte("<html></html>"))
	require.NoError(t, os.Remove(absolutePath))

	query := url.Values{"cache_key": {cacheKey.String()}}
	resp, err := http.Get(p.baseURL + internal_server.PathCachePull + "?" + query.Encode())
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
}
