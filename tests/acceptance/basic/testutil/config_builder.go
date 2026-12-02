package testutil

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/edgecomet/engine/internal/common/config"
	"github.com/edgecomet/engine/internal/common/configtypes"
	"github.com/edgecomet/engine/pkg/types"
)

// Edge Gateway metrics endpoint. Specs read counters from it when a behavior has no other
// observable effect, such as the reason label of a bypass.
const (
	EGMetricsListen = ":9139"
	EGMetricsPath   = "/metrics"
)

// Edge Gateway internal API, as the cache daemon and other gateways call it. The port stays in
// the suite's 9xxx range: a local dev gateway on the default 10071 would answer spec requests
// with its own auth key and fail them with 401.
const (
	egInternalPort = "9131"

	EGInternalListen     = "0.0.0.0:" + egInternalPort
	EGInternalBaseURL    = "http://localhost:" + egInternalPort
	EGInternalAuthKey    = "test-auth-key-12345"
	EGInternalAuthHeader = "X-Internal-Auth"
)

// EGConfigFileName is the Edge Gateway config file every gateway of the suite reads.
const EGConfigFileName = "edge-gateway.yaml"

// ConfigBuilder builds typed daemon configs from TestEnvironmentConfig
type ConfigBuilder struct {
	testConfig *TestEnvironmentConfig
	redisAddr  string
}

// NewConfigBuilder creates a new config builder
func NewConfigBuilder(testConfig *TestEnvironmentConfig, redisAddr string) *ConfigBuilder {
	return &ConfigBuilder{
		testConfig: testConfig,
		redisAddr:  redisAddr,
	}
}

// BuildEGConfig builds Edge Gateway configuration. tempDir receives the request
// event log, which is how specs observe that extracted PageSEO values reach the
// emitted event.
func (b *ConfigBuilder) BuildEGConfig(tempDir string) *config.EgConfig {
	// Convert cache base path to absolute path
	// Tests run from tests/acceptance/basic/, so compute path from test directory
	cacheBasePath := b.testConfig.EdgeGateway.Storage.BasePath
	if !filepath.IsAbs(cacheBasePath) {
		// Get absolute path from current working directory (test directory)
		absCachePath, err := filepath.Abs(cacheBasePath)
		if err == nil {
			cacheBasePath = absCachePath
		}
	}

	return &config.EgConfig{
		Internal: configtypes.InternalConfig{
			Listen:  EGInternalListen,
			AuthKey: EGInternalAuthKey,
		},
		Server: config.ServerConfig{
			Listen:  fmt.Sprintf(":%d", b.testConfig.EdgeGateway.Port),
			Timeout: types.Duration(b.parseDuration(b.testConfig.EdgeGateway.Timeout)),
		},
		Redis: config.RedisConfig{
			Addr:     b.redisAddr,
			Password: b.testConfig.Redis.Password,
			DB:       b.testConfig.Redis.DB,
		},
		Storage: config.GlobalStorageConfig{
			BasePath:     cacheBasePath,
			Compression:  types.CompressionGzip,
			ServeEncoded: true,
		},
		Render: config.GlobalRenderConfig{
			Cache: types.RenderCacheConfig{
				TTL: ptrDuration(1 * time.Hour),
				Expired: &types.CacheExpiredConfig{
					Strategy: types.ExpirationStrategyServeStale,
					StaleTTL: ptrDuration(1 * time.Hour),
				},
			},
		},
		Bypass: config.GlobalBypassConfig{
			Timeout:        ptrDuration(b.parseDuration(b.testConfig.EdgeGateway.Bypass.Timeout)),
			UserAgent:      b.testConfig.EdgeGateway.Bypass.UserAgent,
			SSRFProtection: b.testConfig.EdgeGateway.Bypass.SSRFProtection,
			Cache: types.BypassCacheConfig{
				Enabled:     ptrBool(false),                // Global default: disabled
				TTL:         ptrDuration(30 * time.Minute), // Default: 30m
				StatusCodes: []int{200},                    // Default: cache only 200s
			},
		},
		Registry: config.EdgeRegistryConfig{
			SelectionStrategy: b.testConfig.EdgeGateway.Registry.SelectionStrategy,
		},
		Log: config.LogConfig{
			Level: b.testConfig.EdgeGateway.Log.Level,
			Console: configtypes.ConsoleLogConfig{
				Enabled: true,
				Format:  b.testConfig.EdgeGateway.Log.Format,
			},
		},
		Hosts: config.HostsIncludeConfig{
			Include: "hosts.d/",
		},
		// A globally set request header reaches the origin of every host, including one that
		// configures no headers block of its own. That is deliberate multi-tenant behaviour a
		// spec pins, and the reason the validator warns about it at load.
		Headers: &types.HeadersConfig{
			RequestHeadersSet: map[string]string{SetHeaderGlobal: SetHeaderGlobalValue},
		},
		Metrics: configtypes.MetricsConfig{
			Enabled: true,
			Listen:  EGMetricsListen,
			Path:    EGMetricsPath,
		},
		EventLogging: &configtypes.EventLoggingConfig{
			File: configtypes.EventFileConfig{
				Enabled:  true,
				Path:     EventLogPath(tempDir),
				Template: EventLogTemplate,
			},
		},
	}
}

// BuildSecondaryEGConfig shares the suite's Redis, cache, hosts and eg_id, on its own ports, metrics off.
func (b *ConfigBuilder) BuildSecondaryEGConfig(tempDir string, serverPort, internalPort int, compression string, serveEncoded bool) *config.EgConfig {
	cfg := b.BuildEGConfig(tempDir)
	cfg.Server.Listen = fmt.Sprintf(":%d", serverPort)
	cfg.Internal.Listen = fmt.Sprintf("127.0.0.1:%d", internalPort)
	cfg.Metrics = configtypes.MetricsConfig{Enabled: false}
	cfg.Storage.Compression = compression
	cfg.Storage.ServeEncoded = serveEncoded
	return cfg
}

// BuildRSConfig builds Render Service configuration
func (b *ConfigBuilder) BuildRSConfig() *config.RSConfig {
	return &config.RSConfig{
		Server: config.RSServerConfig{
			ID:     b.testConfig.RenderService.ID,
			Listen: b.testConfig.RenderService.Address,
		},
		Redis: config.RedisConfig{
			Addr:     b.redisAddr,
			Password: b.testConfig.Redis.Password,
			DB:       b.testConfig.Redis.DB,
		},
		Chrome: config.ChromeYAMLConfig{
			PoolSize: fmt.Sprintf("%d", b.testConfig.RenderService.Chrome.PoolSize),
			Warmup: config.WarmupConfig{
				URL:     b.testConfig.RenderService.Chrome.Warmup.URL,
				Timeout: types.Duration(b.parseDuration(b.testConfig.RenderService.Chrome.Warmup.Timeout)),
			},
			Restart: config.RestartConfig{
				AfterCount: b.testConfig.RenderService.Chrome.Restart.AfterCount,
				AfterTime:  types.Duration(b.parseDuration(b.testConfig.RenderService.Chrome.Restart.AfterTime)),
			},
			Render: config.RSRenderConfig{
				MaxTimeout: types.Duration(b.parseDuration(b.testConfig.RenderService.Chrome.Render.MaxTimeout)),
			},
		},
		Log: config.LogConfig{
			Level: b.testConfig.RenderService.Log.Level,
			Console: configtypes.ConsoleLogConfig{
				Enabled: true,
				Format:  b.testConfig.RenderService.Log.Format,
			},
		},
	}
}

// WriteTestConfigs writes Edge Gateway and Render Service configs to temp directory
// Also copies hosts.d/ directory from fixtures
func (b *ConfigBuilder) WriteTestConfigs(tempDir string) error {
	if err := WriteEGConfig(tempDir, b.BuildEGConfig(tempDir)); err != nil {
		return err
	}

	rsData, err := yaml.Marshal(b.BuildRSConfig())
	if err != nil {
		return fmt.Errorf("failed to marshal RS config: %w", err)
	}
	rsPath := filepath.Join(tempDir, "render-service.yaml")
	if err := os.WriteFile(rsPath, rsData, 0644); err != nil {
		return fmt.Errorf("failed to write RS config: %w", err)
	}
	return nil
}

// WriteEGConfig writes tempDir/edge-gateway.yaml and copies the hosts.d/ fixtures next to it.
func WriteEGConfig(tempDir string, egConfig *config.EgConfig) error {
	egData, err := yaml.Marshal(egConfig)
	if err != nil {
		return fmt.Errorf("failed to marshal EG config: %w", err)
	}
	egPath := filepath.Join(tempDir, EGConfigFileName)
	if err := os.WriteFile(egPath, egData, 0644); err != nil {
		return fmt.Errorf("failed to write EG config: %w", err)
	}

	hostsFixtureDir := filepath.Join("fixtures", "configs-local", "hosts.d")
	hostsDestDir := filepath.Join(tempDir, "hosts.d")

	// Create destination directory
	if err := os.MkdirAll(hostsDestDir, 0755); err != nil {
		return fmt.Errorf("failed to create hosts.d directory: %w", err)
	}

	// Read all host files from fixture directory
	hostFiles, err := filepath.Glob(filepath.Join(hostsFixtureDir, "*.yaml"))
	if err != nil {
		return fmt.Errorf("failed to glob host files: %w", err)
	}

	// Copy each host file
	for _, srcFile := range hostFiles {
		data, err := os.ReadFile(srcFile)
		if err != nil {
			return fmt.Errorf("failed to read host file %s: %w", srcFile, err)
		}

		destFile := filepath.Join(hostsDestDir, filepath.Base(srcFile))
		if err := os.WriteFile(destFile, data, 0644); err != nil {
			return fmt.Errorf("failed to write host file %s: %w", destFile, err)
		}
	}

	return nil
}

// LoadHostsConfig loads hosts from hosts.d/ directory in fixtures for test validation
func LoadHostsConfig() (*config.HostsConfig, error) {
	hostsDir := filepath.Join("fixtures", "configs-local", "hosts.d")

	// Glob for all host files
	hostFiles, err := filepath.Glob(filepath.Join(hostsDir, "*.yaml"))
	if err != nil {
		return nil, fmt.Errorf("failed to glob host files: %w", err)
	}

	if len(hostFiles) == 0 {
		return nil, fmt.Errorf("no host files found in %s", hostsDir)
	}

	// Load and merge all host files
	var allHosts []types.Host
	for _, file := range hostFiles {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("failed to read host file %s: %w", file, err)
		}

		var hostsConfig config.HostsConfig
		if err := yaml.Unmarshal(data, &hostsConfig); err != nil {
			return nil, fmt.Errorf("failed to parse host file %s: %w", file, err)
		}

		allHosts = append(allHosts, hostsConfig.Hosts...)
	}

	return &config.HostsConfig{Hosts: allHosts}, nil
}

// GetHost gets a host by ID from hosts config
func GetHost(hostsConfig *config.HostsConfig, hostID int) (*types.Host, error) {
	for i := range hostsConfig.Hosts {
		if hostsConfig.Hosts[i].ID == hostID {
			return &hostsConfig.Hosts[i], nil
		}
	}
	return nil, fmt.Errorf("host with ID %d not found", hostID)
}

// parseDuration is a helper that safely parses duration strings
func (b *ConfigBuilder) parseDuration(s string) time.Duration {
	d, err := time.ParseDuration(s)
	if err != nil {
		// Return 0 for invalid durations - config validation will catch this
		return 0
	}
	return d
}

// ptrDuration returns a pointer to a types.Duration value
func ptrDuration(d time.Duration) *types.Duration {
	v := types.Duration(d)
	return &v
}

// ptrInt returns a pointer to an int value
func ptrInt(i int) *int {
	return &i
}

// ptrBool returns a pointer to a bool value
func ptrBool(b bool) *bool {
	return &b
}
