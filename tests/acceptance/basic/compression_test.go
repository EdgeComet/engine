package acceptance_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/edgecomet/engine/internal/edge/cache"
	"github.com/edgecomet/engine/pkg/types"
	"github.com/edgecomet/engine/tests/acceptance/basic/testutil"
)

const (
	compressionPagePath      = "/compression-test/"
	compressionPageMarker    = "COMPRESSION_TEST_PAGE"
	compressionPageTitle     = "Compression Test Page"
	compressionSmallPagePath = "/static/simple.html"
	compressionDimension     = "desktop"
	compressionDimensionID   = 1
	compressionSourceCache   = "render_cache"
	compressionSourceRender  = "render"
	compressionRecachePath   = "/internal/cache/recache"

	// go run builds the gateway before it listens.
	compressionGatewayStartTimeout = 90 * time.Second
	compressionGatewayStopTimeout  = 10 * time.Second
	compressionPollInterval        = 500 * time.Millisecond
	compressionRequestTimeout      = 60 * time.Second
)

var gzipMagic = []byte{0x1f, 0x8b}

// compressionGateway is the suite gateway (gzip) or an extra one sharing its Redis, cache and RS.
type compressionGateway struct {
	baseURL   string
	cmd       *exec.Cmd
	configDir string
}

func startCompressionGateway(algorithm string) *compressionGateway {
	return startGatewayWith(algorithm, true)
}

// startGatewayWith starts an extra gateway storing algorithm, with storage.serve_encoded set to serveEncoded.
func startGatewayWith(algorithm string, serveEncoded bool) *compressionGateway {
	configDir, err := os.MkdirTemp("", "eg-compression-*")
	Expect(err).NotTo(HaveOccurred())

	serverPort := findAvailablePort()
	egConfig := testutil.NewConfigBuilder(testEnv.Config, testEnv.MiniRedis.Addr()).
		BuildSecondaryEGConfig(configDir, serverPort, findAvailablePort(), algorithm, serveEncoded)
	Expect(testutil.WriteEGConfig(configDir, egConfig)).To(Succeed())

	cmd := exec.Command("go", "run", ".", "-c", filepath.Join(configDir, testutil.EGConfigFileName))
	cmd.Dir = filepath.Join("..", "..", "..", "cmd", "edge-gateway")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if os.Getenv("DEBUG") != "" || os.Getenv("VERBOSE") != "" {
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
	} else {
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
	}
	Expect(cmd.Start()).To(Succeed())

	gateway := &compressionGateway{
		baseURL:   fmt.Sprintf("http://localhost:%d", serverPort),
		cmd:       cmd,
		configDir: configDir,
	}
	Eventually(func() bool {
		return checkHTTPHealth(serverPort)
	}, compressionGatewayStartTimeout, compressionPollInterval).Should(BeTrue(), "%s gateway did not start", algorithm)
	return gateway
}

// stop ends the whole process group: go run leaves the gateway binary as a child.
func (g *compressionGateway) stop() {
	if g.cmd == nil || g.cmd.Process == nil {
		return
	}
	if pgid, err := syscall.Getpgid(g.cmd.Process.Pid); err == nil {
		syscall.Kill(-pgid, syscall.SIGTERM)
	} else {
		g.cmd.Process.Signal(os.Interrupt)
	}

	done := make(chan error, 1)
	go func() { done <- g.cmd.Wait() }()
	select {
	case <-done:
	case <-time.After(compressionGatewayStopTimeout):
		if pgid, err := syscall.Getpgid(g.cmd.Process.Pid); err == nil {
			syscall.Kill(-pgid, syscall.SIGKILL)
		}
		<-done
	}
	g.cmd = nil
	os.RemoveAll(g.configDir)
}

// gatewayStoringWith returns the suite's gateway for gzip and starts an extra one otherwise.
func gatewayStoringWith(algorithm string) *compressionGateway {
	if algorithm == types.CompressionGzip {
		return &compressionGateway{baseURL: testEnv.Config.EGBaseURL()}
	}
	return startCompressionGateway(algorithm)
}

func (g *compressionGateway) render(path string) *TestResponse {
	return testEnv.RequestRenderAt(g.baseURL, path, testEnv.Config.Test.ValidAPIKey)
}

func compressionCacheMetadata(path string) map[string]string {
	cacheKey, err := testEnv.GetCacheKey(testEnv.Config.TestPagesURL()+path, compressionDimension)
	Expect(err).NotTo(HaveOccurred())
	metadata, err := testEnv.GetCacheMetadata(cacheKey)
	Expect(err).NotTo(HaveOccurred())
	Expect(metadata).To(HaveKey("file_path"))
	return metadata
}

func compressionAbsolutePath(relativePath string) string {
	basePath, err := filepath.Abs(testEnv.Config.EdgeGateway.Storage.BasePath)
	Expect(err).NotTo(HaveOccurred())
	return filepath.Join(basePath, relativePath)
}

func compressionMetadataInt(metadata map[string]string, field string) int64 {
	value, err := strconv.ParseInt(metadata[field], 10, 64)
	Expect(err).NotTo(HaveOccurred(), "metadata field %s", field)
	return value
}

// expectStoredAs checks the entry's file and returns its stored bytes decoded.
func expectStoredAs(metadata map[string]string, algorithm string) []byte {
	relativePath := metadata["file_path"]
	Expect(relativePath).To(HaveSuffix(cache.GetCompressionExt(algorithm)))
	Expect(cache.DetectAlgorithmFromPath(relativePath)).To(Equal(algorithm))

	stored, err := os.ReadFile(compressionAbsolutePath(relativePath))
	Expect(err).NotTo(HaveOccurred(), "the entry's file should exist on disk")
	Expect(int64(len(stored))).To(Equal(compressionMetadataInt(metadata, "disk_size")))
	Expect(compressionMetadataInt(metadata, "disk_size")).To(BeNumerically("<", compressionMetadataInt(metadata, "size")))
	if algorithm == types.CompressionGzip {
		Expect(stored[:len(gzipMagic)]).To(Equal(gzipMagic))
	}

	decoded, err := cache.Decompress(stored, relativePath)
	Expect(err).NotTo(HaveOccurred())
	Expect(int64(len(decoded))).To(Equal(compressionMetadataInt(metadata, "size")))
	return decoded
}

func precacheCompressionPage(path string) *TestResponse {
	payload, err := json.Marshal(map[string]interface{}{
		"url":          testEnv.Config.TestPagesURL() + path,
		"host_id":      testEnv.Config.Test.HostID,
		"dimension_id": compressionDimensionID,
	})
	Expect(err).NotTo(HaveOccurred())

	req, err := http.NewRequest(http.MethodPost, testutil.EGInternalBaseURL+compressionRecachePath, bytes.NewReader(payload))
	Expect(err).NotTo(HaveOccurred())
	req.Header.Set(testutil.EGInternalAuthHeader, testutil.EGInternalAuthKey)
	req.Header.Set("Content-Type", "application/json")

	resp, err := (&http.Client{Timeout: compressionRequestTimeout}).Do(req)
	if err != nil {
		return &TestResponse{Error: err}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return &TestResponse{StatusCode: resp.StatusCode, Headers: resp.Header, Body: string(body), Error: err}
}

var _ = Describe("Cache Compression", Serial, func() {
	for _, algorithm := range []string{types.CompressionGzip, types.CompressionSnappy, types.CompressionLZ4} {
		Context("with "+algorithm+" storage", Ordered, func() {
			var gateway *compressionGateway

			BeforeAll(func() {
				gateway = gatewayStoringWith(algorithm)
			})

			AfterAll(func() {
				gateway.stop()
			})

			It("should compress cached content and serve correctly on cache hit", func() {
				path := compressionPagePath + "article-" + algorithm

				By("Rendering a page larger than the compression threshold")
				response := gateway.render(path)
				Expect(response.Error).NotTo(HaveOccurred())
				Expect(response.StatusCode).To(Equal(http.StatusOK))
				Expect(response.Headers.Get("EC-Source")).To(Equal(compressionSourceRender))
				Expect(response.Body).To(ContainSubstring(compressionPageTitle))

				By("Verifying the entry is stored as " + algorithm)
				decoded := expectStoredAs(compressionCacheMetadata(path), algorithm)

				By("Serving the entry from cache")
				hit := gateway.render(path)
				Expect(hit.Error).NotTo(HaveOccurred())
				Expect(hit.StatusCode).To(Equal(http.StatusOK))
				Expect(hit.Headers.Get("EC-Source")).To(Equal(compressionSourceCache))
				Expect(hit.Body).To(ContainSubstring(compressionPageMarker))
				Expect(hit.Body).To(Equal(response.Body), "the hit should serve the rendered page")
				Expect(hit.Body).To(Equal(string(decoded)), "the hit should serve the stored page")
			})

			It("should not compress content below minimum threshold", func() {
				By("Rendering a small page")
				response := gateway.render(compressionSmallPagePath)
				Expect(response.Error).NotTo(HaveOccurred())
				Expect(response.StatusCode).To(Equal(http.StatusOK))

				metadata := compressionCacheMetadata(compressionSmallPagePath)
				Expect(compressionMetadataInt(metadata, "size")).To(BeNumerically("<", types.CompressionMinSize),
					"the fixture must stay under the compression threshold")

				By("Verifying the file is stored raw")
				filePath := metadata["file_path"]
				Expect(cache.IsCompressed(filePath)).To(BeFalse())
				Expect(filePath).To(HaveSuffix(".html"))
				stored, err := os.ReadFile(compressionAbsolutePath(filePath))
				Expect(err).NotTo(HaveOccurred())
				Expect(string(stored)).To(Equal(response.Body))

				By("Serving the raw entry from cache")
				hit := gateway.render(compressionSmallPagePath)
				Expect(hit.Headers.Get("EC-Source")).To(Equal(compressionSourceCache))
				Expect(hit.Body).To(Equal(response.Body))
			})

			It("should serve uncompressed legacy cache files", func() {
				path := compressionPagePath + "legacy-" + algorithm

				By("Rendering a page to get its cache entry")
				response := gateway.render(path)
				Expect(response.Error).NotTo(HaveOccurred())
				Expect(response.StatusCode).To(Equal(http.StatusOK))

				cacheKey, err := testEnv.GetCacheKey(testEnv.Config.TestPagesURL()+path, compressionDimension)
				Expect(err).NotTo(HaveOccurred())
				compressedPath := compressionCacheMetadata(path)["file_path"]
				ext := cache.GetCompressionExt(algorithm)
				Expect(compressedPath).To(HaveSuffix(ext))

				By("Pointing the entry at an uncompressed copy of the page")
				legacyPath := compressedPath[:len(compressedPath)-len(ext)]
				Expect(legacyPath).To(HaveSuffix(".html"))
				absoluteLegacyPath := compressionAbsolutePath(legacyPath)
				Expect(os.MkdirAll(filepath.Dir(absoluteLegacyPath), 0755)).To(Succeed())
				Expect(os.WriteFile(absoluteLegacyPath, []byte(response.Body), 0644)).To(Succeed())
				Expect(testEnv.RedisClient.HSet(testEnv.RedisClient.Context(), "meta:"+cacheKey,
					"file_path", legacyPath).Err()).To(Succeed())

				By("Serving the legacy file from cache")
				legacy := gateway.render(path)
				Expect(legacy.Error).NotTo(HaveOccurred())
				Expect(legacy.StatusCode).To(Equal(http.StatusOK))
				Expect(legacy.Headers.Get("EC-Source")).To(Equal(compressionSourceCache))
				Expect(legacy.Body).To(Equal(response.Body))
			})
		})
	}

	Context("with entries written under an earlier format", func() {
		It("should keep serving a snappy entry after a restart with gzip", func() {
			path := compressionPagePath + "mixed-snappy"

			By("Rendering the page on a gateway that stores snappy")
			snappyGateway := startCompressionGateway(types.CompressionSnappy)
			DeferCleanup(snappyGateway.stop)
			response := snappyGateway.render(path)
			Expect(response.Error).NotTo(HaveOccurred())
			Expect(response.StatusCode).To(Equal(http.StatusOK))
			expectStoredAs(compressionCacheMetadata(path), types.CompressionSnappy)

			By("Stopping the snappy gateway")
			snappyGateway.stop()

			By("Serving the snappy entry from the gzip gateway")
			gzipGateway := gatewayStoringWith(types.CompressionGzip)
			hit := gzipGateway.render(path)
			Expect(hit.Error).NotTo(HaveOccurred())
			Expect(hit.StatusCode).To(Equal(http.StatusOK))
			Expect(hit.Headers.Get("EC-Source")).To(Equal(compressionSourceCache))
			Expect(hit.Body).To(Equal(response.Body))

			By("Storing a new page as gzip next to it")
			gzipPath := compressionPagePath + "mixed-gzip"
			fresh := gzipGateway.render(gzipPath)
			Expect(fresh.StatusCode).To(Equal(http.StatusOK))
			expectStoredAs(compressionCacheMetadata(gzipPath), types.CompressionGzip)
			Expect(gzipGateway.render(gzipPath).Headers.Get("EC-Source")).To(Equal(compressionSourceCache))
			Expect(gzipGateway.render(path).Body).To(Equal(response.Body))
		})
	})

	Context("with precache", func() {
		It("should store a precached page as gzip and serve it", func() {
			path := compressionPagePath + "precached"

			By("Asking the gateway to precache the page")
			resp := precacheCompressionPage(path)
			Expect(resp.Error).NotTo(HaveOccurred())
			Expect(resp.StatusCode).To(Equal(http.StatusOK), "Recache should succeed: "+resp.Body)

			By("Verifying the precached entry is a gzip file")
			metadata := compressionCacheMetadata(path)
			Expect(metadata["source"]).To(Equal(compressionSourceRender))
			decoded := expectStoredAs(metadata, types.CompressionGzip)
			Expect(string(decoded)).To(ContainSubstring(compressionPageMarker))

			By("Serving the precached page from cache")
			hit := testEnv.RequestRender(path)
			Expect(hit.Error).NotTo(HaveOccurred())
			Expect(hit.StatusCode).To(Equal(http.StatusOK))
			Expect(hit.Headers.Get("EC-Source")).To(Equal(compressionSourceCache))
			Expect(hit.Body).To(Equal(string(decoded)))
		})
	})
})
