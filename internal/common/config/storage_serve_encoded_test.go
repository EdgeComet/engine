package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loadStorageSection(t *testing.T, storage string) *EgConfig {
	t.Helper()

	path := filepath.Join(t.TempDir(), "edge-gateway.yaml")
	require.NoError(t, os.WriteFile(path, []byte("storage:\n  base_path: /tmp/cache\n"+storage), 0o644))
	cm := &EGConfigManager{}
	require.NoError(t, cm.loadMainConfig(path))
	return cm.config
}

func TestLoadMainConfig_StorageServeEncoded(t *testing.T) {
	t.Run("the strict loader accepts serve_encoded", func(t *testing.T) {
		cfg := loadStorageSection(t, "  compression: gzip\n  serve_encoded: true\n")
		assert.True(t, cfg.Storage.ServeEncoded)
	})

	t.Run("serve_encoded defaults to false", func(t *testing.T) {
		cfg := loadStorageSection(t, "  compression: gzip\n")
		assert.False(t, cfg.Storage.ServeEncoded)
	})
}
