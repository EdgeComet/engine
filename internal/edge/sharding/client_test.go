package sharding

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

const (
	pullClientPeerID   = "eg-pull-peer"
	pullClientAuthKey  = "test-auth"
	pullClientProtocol = "http"
	pullClientTimeout  = 5 * time.Second
	pullClientBodySize = 4096
	pullClientRounds   = 20
)

// fasthttp returns a released response's body buffer to a shared pool, so a slice of it is overwritten by the next response.
func TestFastHTTPClient_PulledContentOutlivesTheResponse(t *testing.T) {
	p := startPullEndpoint(t)
	first := bytes.Repeat([]byte("A"), pullClientBodySize)
	second := bytes.Repeat([]byte("B"), pullClientBodySize)
	firstKey, _ := p.storeEntry(t, 1, "", first, first)
	secondKey, _ := p.storeEntry(t, 2, "", second, second)

	registry, mr := setupTestRegistry(t)
	seedEG(t, mr, pullClientPeerID, strings.TrimPrefix(p.baseURL, pullClientProtocol+"://"), true)
	client := NewFastHTTPClient(registry, pullClientAuthKey, pullClientProtocol, pullClientTimeout, zap.NewNop())
	ctx := context.Background()

	for i := 0; i < pullClientRounds; i++ {
		pulledFirst, err := client.Pull(ctx, pullClientPeerID, &PullRequest{HostID: firstKey.HostID, DimensionID: firstKey.DimensionID, URLHash: firstKey.URLHash})
		require.NoError(t, err)
		pulledSecond, err := client.Pull(ctx, pullClientPeerID, &PullRequest{HostID: secondKey.HostID, DimensionID: secondKey.DimensionID, URLHash: secondKey.URLHash})
		require.NoError(t, err)

		require.True(t, bytes.Equal(first, pulledFirst.Content), "first pull changed after the second pull")
		assert.True(t, bytes.Equal(second, pulledSecond.Content))
	}
}
