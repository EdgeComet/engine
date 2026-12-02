package cache

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	"github.com/edgecomet/engine/pkg/types"
)

const (
	variantFilePath = "1/2026/12/02/10/00/abc_1.html"
	acceptGzip      = "gzip, br"
	acceptIdentity  = "identity"
	variantCacheTTL = time.Hour
)

var variantPage = []byte(strings.Repeat("<p>a page well above the compression threshold</p>\n", 60))

func storedAs(t *testing.T, algorithm string) ([]byte, *CacheMetadata) {
	t.Helper()

	stored, ext, err := Compress(variantPage, algorithm)
	require.NoError(t, err)
	return stored, &CacheMetadata{
		FilePath: variantFilePath + ext,
		Size:     int64(len(variantPage)),
		DiskSize: int64(len(stored)),
	}
}

func TestNegotiate(t *testing.T) {
	tests := []struct {
		name           string
		serveEncoded   bool
		acceptEncoding string
		algorithm      string
		wantStored     bool
		wantVary       bool
	}{
		{"gzip entry, gzip client", true, acceptGzip, types.CompressionGzip, true, true},
		{"gzip entry, identity client", true, acceptIdentity, types.CompressionGzip, false, true},
		{"gzip entry, no header", true, "", types.CompressionGzip, false, true},
		{"gzip entry, serve_encoded off", false, acceptGzip, types.CompressionGzip, false, false},
		{"snappy entry", true, acceptGzip, types.CompressionSnappy, false, false},
		{"lz4 entry", true, acceptGzip, types.CompressionLZ4, false, false},
		{"raw entry", true, acceptGzip, types.CompressionNone, false, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stored, vary := Negotiate(tt.serveEncoded, []byte(tt.acceptEncoding), tt.algorithm)
			assert.Equal(t, tt.wantStored, stored)
			assert.Equal(t, tt.wantVary, vary)
		})
	}
}

func TestSelectVariant(t *testing.T) {
	t.Run("gzip client gets the stored bytes", func(t *testing.T) {
		stored, metadata := storedAs(t, types.CompressionGzip)

		variant, err := SelectVariant(true, []byte(acceptGzip), stored, metadata)

		require.NoError(t, err)
		assert.Equal(t, stored, variant.Body)
		assert.Equal(t, ContentEncodingGzip, variant.ContentEncoding)
		assert.True(t, variant.VaryAcceptEncoding)
	})

	t.Run("identity client gets the decoded page with Vary", func(t *testing.T) {
		stored, metadata := storedAs(t, types.CompressionGzip)

		variant, err := SelectVariant(true, []byte(acceptIdentity), stored, metadata)

		require.NoError(t, err)
		assert.Equal(t, variantPage, variant.Body)
		assert.Empty(t, variant.ContentEncoding)
		assert.True(t, variant.VaryAcceptEncoding)
	})

	t.Run("serve_encoded off decodes without Vary", func(t *testing.T) {
		stored, metadata := storedAs(t, types.CompressionGzip)

		variant, err := SelectVariant(false, []byte(acceptGzip), stored, metadata)

		require.NoError(t, err)
		assert.Equal(t, IdentityVariant(variantPage), variant)
	})

	t.Run("snappy entry decodes without Vary", func(t *testing.T) {
		stored, metadata := storedAs(t, types.CompressionSnappy)

		variant, err := SelectVariant(true, []byte(acceptGzip), stored, metadata)

		require.NoError(t, err)
		assert.Equal(t, IdentityVariant(variantPage), variant)
	})

	t.Run("a short file is refused on the pass-through branch", func(t *testing.T) {
		stored, metadata := storedAs(t, types.CompressionGzip)

		_, err := SelectVariant(true, []byte(acceptGzip), stored[:len(stored)-1], metadata)

		assert.ErrorIs(t, err, ErrStoredSizeMismatch)
		assert.ErrorIs(t, err, ErrDecompression)
	})

	t.Run("the size check does not apply to the identity branch", func(t *testing.T) {
		stored, metadata := storedAs(t, types.CompressionGzip)
		metadata.DiskSize++

		variant, err := SelectVariant(true, []byte(acceptIdentity), stored, metadata)

		require.NoError(t, err)
		assert.Equal(t, variantPage, variant.Body)
	})

	t.Run("corrupt gzip on the identity branch is a decode error", func(t *testing.T) {
		stored, metadata := storedAs(t, types.CompressionGzip)
		corrupt := bytes.Repeat([]byte{0xff}, len(stored))

		_, err := SelectVariant(true, []byte(acceptIdentity), corrupt, metadata)

		assert.ErrorIs(t, err, ErrDecompression)
		assert.NotErrorIs(t, err, ErrStoredSizeMismatch)
	})
}

// cacheServiceWith stores entry's metadata and writes stored to its file.
func cacheServiceWith(t *testing.T, stored []byte, entry *CacheMetadata) (*CacheService, *MetadataStore, *types.CacheKey) {
	t.Helper()

	ms, _ := setupTestMetadataStore(t)
	cacheKey := &types.CacheKey{HostID: 1, DimensionID: 1, URLHash: 0xabc}
	entry.Key = cacheKey.String()
	entry.CreatedAt = time.Now().UTC()
	entry.ExpiresAt = entry.CreatedAt.Add(variantCacheTTL)
	require.NoError(t, ms.StoreMetadata(context.Background(), entry, cacheKey, 0))

	absolutePath, err := ms.GetAbsoluteFilePath(entry.FilePath)
	require.NoError(t, err)
	fs := NewFilesystemCache(zap.NewNop())
	require.NoError(t, fs.WriteHTML(absolutePath, stored))
	return NewCacheService(ms, fs, zap.NewNop()), ms, cacheKey
}

func storedMetadata(t *testing.T, ms *MetadataStore, cacheKey *types.CacheKey) *CacheMetadata {
	t.Helper()

	entry, err := ms.GetCacheEntry(context.Background(), cacheKey)
	require.NoError(t, err)
	return entry
}

func TestGetCacheFile_Variants(t *testing.T) {
	t.Run("gzip entry goes out as stored to a gzip client", func(t *testing.T) {
		stored, entry := storedAs(t, types.CompressionGzip)
		cs, _, _ := cacheServiceWith(t, stored, entry)

		resp, err := cs.GetCacheFile(entry, true, []byte(acceptGzip), zap.NewNop())

		require.NoError(t, err)
		assert.True(t, resp.IsMemoryBased())
		assert.Equal(t, stored, resp.Body)
		assert.Equal(t, ContentEncodingGzip, resp.ContentEncoding)
		assert.True(t, resp.VaryAcceptEncoding)
		assert.Equal(t, int64(len(variantPage)), resp.ContentSize, "page_size stays the decoded size")
	})

	t.Run("a size mismatch is a miss that deletes the unchanged metadata", func(t *testing.T) {
		stored, entry := storedAs(t, types.CompressionGzip)
		cs, ms, cacheKey := cacheServiceWith(t, stored[:len(stored)/2], entry)

		resp, err := cs.GetCacheFile(entry, true, []byte(acceptGzip), zap.NewNop())

		assert.Nil(t, resp)
		assert.ErrorIs(t, err, ErrStoredSizeMismatch)
		assert.Nil(t, storedMetadata(t, ms, cacheKey))
	})

	t.Run("a decode failure on the identity branch deletes the metadata", func(t *testing.T) {
		stored, entry := storedAs(t, types.CompressionGzip)
		cs, ms, cacheKey := cacheServiceWith(t, bytes.Repeat([]byte{0xff}, len(stored)), entry)

		resp, err := cs.GetCacheFile(entry, true, []byte(acceptIdentity), zap.NewNop())

		assert.Nil(t, resp)
		assert.ErrorIs(t, err, ErrDecompression)
		assert.NotErrorIs(t, err, ErrStoredSizeMismatch)
		assert.Nil(t, storedMetadata(t, ms, cacheKey))
	})

	t.Run("a missing file deletes the metadata as before", func(t *testing.T) {
		stored, entry := storedAs(t, types.CompressionGzip)
		cs, ms, cacheKey := cacheServiceWith(t, stored, entry)
		absolutePath, err := ms.GetAbsoluteFilePath(entry.FilePath)
		require.NoError(t, err)
		require.NoError(t, os.Remove(absolutePath))

		_, err = cs.GetCacheFile(entry, true, []byte(acceptGzip), zap.NewNop())

		assert.ErrorIs(t, err, ErrDecompression)
		assert.Nil(t, storedMetadata(t, ms, cacheKey))
	})

	t.Run("a raw entry stays file-based with no encoding", func(t *testing.T) {
		small := []byte("<html>small</html>")
		entry := &CacheMetadata{FilePath: variantFilePath, Size: int64(len(small)), DiskSize: int64(len(small))}
		cs, _, _ := cacheServiceWith(t, small, entry)

		resp, err := cs.GetCacheFile(entry, true, []byte(acceptGzip), zap.NewNop())

		require.NoError(t, err)
		assert.True(t, resp.IsFileBased())
		assert.False(t, resp.IsMemoryBased())
		assert.Empty(t, resp.ContentEncoding)
		assert.False(t, resp.VaryAcceptEncoding)
	})
}
