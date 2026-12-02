package sharding_test

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/edgecomet/engine/internal/common/hash"
	"github.com/edgecomet/engine/pkg/types"
)

const (
	compressionHostID          = 1
	compressionDimensionID     = 1
	compressionMetaKeyPrefix   = "meta:"
	compressionSourceCache     = "render_cache"
	compressionSourceRender    = "render"
	compressionPageMarker      = "COMPRESSION_TEST_PAGE"
	compressionFasthttpSidecar = ".fasthttp.*"
	compressionPullPath        = "/internal/cache/pull"
	compressionRawExt          = ".html"
	compressionClusterTimeout  = 15 * time.Second
)

func gunzip(stored []byte) []byte {
	zr, err := gzip.NewReader(bytes.NewReader(stored))
	Expect(err).NotTo(HaveOccurred())
	decoded, err := io.ReadAll(zr)
	Expect(err).NotTo(HaveOccurred())
	return decoded
}

// restartEG1With restarts EG1 with another storage.compression and waits for the cluster.
func restartEG1With(algorithm string) {
	Expect(testEnv.UpdateStorageCompression(1, algorithm)).To(Succeed())
	Expect(testEnv.RestartEG(1)).To(Succeed())
	Expect(testEnv.WaitForClusterSize(3, compressionClusterTimeout)).To(Succeed())
}

// compressionMetaKey returns the Redis metadata key of a test page.
func compressionMetaKey(normalizer *hash.URLNormalizer, path string) string {
	result, err := normalizer.Normalize(testEnv.Config.TestPagesURL()+path, nil)
	Expect(err).NotTo(HaveOccurred())
	return testEnv.BuildCacheKey(compressionHostID, compressionDimensionID, normalizer.Hash(result.NormalizedURL))
}

func egStorageFile(egNum int, relativePath string) string {
	var basePath string
	switch egNum {
	case 1:
		basePath = testEnv.Config.EdgeGateway1.Storage.BasePath
	case 2:
		basePath = testEnv.Config.EdgeGateway2.Storage.BasePath
	case 3:
		basePath = testEnv.Config.EdgeGateway3.Storage.BasePath
	}
	absBasePath, err := filepath.Abs(basePath)
	Expect(err).NotTo(HaveOccurred())
	return filepath.Join(absBasePath, relativePath)
}

func metadataInt(metadata map[string]string, field string) int64 {
	value, err := strconv.ParseInt(strings.TrimSpace(metadata[field]), 10, 64)
	Expect(err).NotTo(HaveOccurred(), "metadata field %s", field)
	return value
}

// pullFromEG1 pulls like the cluster manager: net/http's default transport, which asks for gzip.
func pullFromEG1(metaKey string) (*http.Response, []byte) {
	cacheKey := strings.TrimPrefix(metaKey, compressionMetaKeyPrefix)
	resp, err := testEnv.CallInternalAPI(1, compressionPullPath+"?cache_key="+url.QueryEscape(cacheKey), http.MethodGet, nil)
	Expect(err).NotTo(HaveOccurred())
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	Expect(err).NotTo(HaveOccurred())
	return resp, body
}

// expectPulledAsStored checks that a pull answered with the stored file, untouched.
func expectPulledAsStored(metaKey, relativePath string) {
	absolutePath := egStorageFile(1, relativePath)
	stored, err := os.ReadFile(absolutePath)
	Expect(err).NotTo(HaveOccurred())

	resp, pulled := pullFromEG1(metaKey)
	Expect(resp.StatusCode).To(Equal(http.StatusOK))
	Expect(resp.Header.Get("Content-Encoding")).To(BeEmpty())
	Expect(resp.Uncompressed).To(BeFalse(), "the client had to decode the answer")
	Expect(pulled).To(Equal(stored))

	sidecars, err := filepath.Glob(absolutePath + compressionFasthttpSidecar)
	Expect(err).NotTo(HaveOccurred())
	Expect(sidecars).To(BeEmpty())
}

var _ = Describe("Compression Replication", Serial, func() {
	var (
		normalizer *hash.URLNormalizer
	)

	BeforeEach(func() {
		normalizer = hash.NewURLNormalizer()
	})

	Context("Push Flow with Compression", Serial, func() {
		It("should push compressed content to remote EG and serve correctly", func() {
			By("Making a render request via EG1 to generate compressed cache")
			response1 := testEnv.RequestViaEG1("/compression-test/push-test", "compression-push-test")

			Expect(response1.Error).To(BeNil())
			Expect(response1.StatusCode).To(Equal(200))
			Expect(response1.Headers.Get("EC-Source")).To(Equal(compressionSourceRender))
			Expect(response1.Body).To(ContainSubstring("Compression Test Page"))
			Expect(response1.Body).To(ContainSubstring(compressionPageMarker))

			cacheKey := compressionMetaKey(normalizer, "/compression-test/push-test")

			By("Verifying cache metadata exists and has .gz extension")
			metadata, err := testEnv.GetRedisMetadata(cacheKey)
			Expect(err).To(BeNil())

			filePath, exists := metadata["file_path"]
			Expect(exists).To(BeTrue(), "file_path should exist in metadata")
			Expect(filePath).To(HaveSuffix(types.ExtGzip), "Compressed file should have .gz extension")

			By("Verifying eg_ids contains 2 EGs (RF=2, push occurred)")
			egIDs, err := testEnv.GetEGIDs(cacheKey)
			Expect(err).To(BeNil())
			Expect(len(egIDs)).To(Equal(2), "eg_ids should have 2 EGs after push")
			Expect(egIDs).To(ContainElement("eg1"), "eg1 must be in eg_ids")

			By("Determining which EG received the push")
			var pushedToEG int
			for _, id := range egIDs {
				if id != "eg1" {
					switch id {
					case "eg2":
						pushedToEG = 2
					case "eg3":
						pushedToEG = 3
					}
					break
				}
			}
			Expect(pushedToEG).NotTo(Equal(0), "Should have found pushed EG")

			By("Verifying the pushed file holds the same gzip bytes as EG1's")
			eg1File, err := os.ReadFile(egStorageFile(1, filePath))
			Expect(err).NotTo(HaveOccurred())
			pushedFile, err := os.ReadFile(egStorageFile(pushedToEG, filePath))
			Expect(err).NotTo(HaveOccurred())
			Expect(pushedFile).To(Equal(eg1File))

			By("Requesting via the EG that received the push (should serve from local cache)")
			var response2 *TestResponse
			switch pushedToEG {
			case 2:
				response2 = testEnv.RequestViaEG2("/compression-test/push-test", "compression-push-verify-eg2")
			case 3:
				response2 = testEnv.RequestViaEG3("/compression-test/push-test", "compression-push-verify-eg3")
			}

			Expect(response2.Error).To(BeNil())
			Expect(response2.StatusCode).To(Equal(200))
			Expect(response2.Headers.Get("EC-Source")).To(Equal(compressionSourceCache),
				"Should serve from cache (local file from push)")

			By("Verifying decompressed content matches original")
			Expect(response2.Body).To(Equal(response1.Body),
				"Decompressed content should match original render")
		})

		It("should verify compressed file exists on disk with correct extension", func() {
			By("Making a render request via EG1")
			response := testEnv.RequestViaEG1("/compression-test/disk-verify", "compression-disk-verify")

			Expect(response.Error).To(BeNil())
			Expect(response.StatusCode).To(Equal(200))

			By("Getting cache metadata")
			metadata, err := testEnv.GetRedisMetadata(compressionMetaKey(normalizer, "/compression-test/disk-verify"))
			Expect(err).To(BeNil())

			filePath := metadata["file_path"]
			Expect(filePath).To(HaveSuffix(types.ExtGzip))

			By("Verifying the file on EG1's disk is gzip that decodes to the page")
			stored, statErr := os.ReadFile(egStorageFile(1, filePath))
			Expect(statErr).To(BeNil(), "Compressed file should exist on EG1's disk")
			Expect(string(gunzip(stored))).To(Equal(response.Body))
		})
	})

	Context("Pull Flow with Compression", Serial, func() {
		It("should pull compressed content from remote EG and store locally", func() {
			By("Making initial request via EG1 (no push, pull-only mode)")
			// Use compression-pull-only path that has push_on_render: false and generates > 1024 bytes
			response1 := testEnv.RequestViaEG1("/compression-pull-only/pull-test", "compression-pull-initial")

			Expect(response1.Error).To(BeNil())
			Expect(response1.StatusCode).To(Equal(200))
			Expect(response1.Headers.Get("EC-Source")).To(Equal(compressionSourceRender))

			cacheKey := compressionMetaKey(normalizer, "/compression-pull-only/pull-test")

			By("Verifying eg_ids contains only eg1 (no push)")
			egIDs, err := testEnv.GetEGIDs(cacheKey)
			Expect(err).To(BeNil())
			Expect(egIDs).To(Equal([]string{"eg1"}), "eg_ids should only contain eg1")

			By("Verifying file has compression extension")
			metadata, err := testEnv.GetRedisMetadata(cacheKey)
			Expect(err).To(BeNil())
			filePath := metadata["file_path"]
			Expect(filePath).To(HaveSuffix(types.ExtGzip), "File should have .gz extension")

			By("Making request via EG2 (should pull from EG1)")
			response2 := testEnv.RequestViaEG2("/compression-pull-only/pull-test", "compression-pull-eg2")

			Expect(response2.Error).To(BeNil())
			Expect(response2.StatusCode).To(Equal(200))
			Expect(response2.Headers.Get("EC-Source")).To(Equal(compressionSourceCache),
				"Should serve from cache (pulled from EG1)")

			By("Verifying decompressed content matches original")
			Expect(response2.Body).To(Equal(response1.Body),
				"Pulled and decompressed content should match original")

			By("Verifying EG2 added itself to eg_ids (replicate_on_pull=true for pull-only)")
			Eventually(func() []string {
				ids, _ := testEnv.GetEGIDs(cacheKey)
				return ids
			}, "3s", "200ms").Should(HaveLen(2),
				"eg_ids should be updated to contain 2 EGs")

			egIDsAfterPull, err := testEnv.GetEGIDs(cacheKey)
			Expect(err).To(BeNil())
			Expect(egIDsAfterPull).To(ContainElement("eg1"))
			Expect(egIDsAfterPull).To(ContainElement("eg2"))
		})

		It("should store pulled compressed file with correct extension on target EG", func() {
			By("Making initial request via EG1")
			response1 := testEnv.RequestViaEG1("/compression-pull-only/pull-disk", "compression-pull-disk-initial")

			Expect(response1.Error).To(BeNil())
			Expect(response1.StatusCode).To(Equal(200))

			By("Getting cache metadata")
			cacheKey := compressionMetaKey(normalizer, "/compression-pull-only/pull-disk")
			metadata, err := testEnv.GetRedisMetadata(cacheKey)
			Expect(err).To(BeNil())
			filePath := metadata["file_path"]
			Expect(filePath).To(HaveSuffix(types.ExtGzip))

			By("Pulling via EG2")
			response2 := testEnv.RequestViaEG2("/compression-pull-only/pull-disk", "compression-pull-disk-eg2")
			Expect(response2.Error).To(BeNil())
			Expect(response2.StatusCode).To(Equal(200))
			Expect(response2.Headers.Get("EC-Source")).To(Equal(compressionSourceCache))

			By("Waiting for EG2 to replicate locally")
			Eventually(func() []string {
				ids, _ := testEnv.GetEGIDs(cacheKey)
				return ids
			}, "3s", "200ms").Should(ContainElement("eg2"))

			By("Verifying EG2 stored EG1's gzip bytes unchanged")
			absoluteFilePath := egStorageFile(2, filePath)
			Eventually(func() error {
				_, err := os.Stat(absoluteFilePath)
				return err
			}, "3s", "200ms").Should(BeNil(),
				"Compressed file should exist on EG2's disk after pull")

			eg1File, err := os.ReadFile(egStorageFile(1, filePath))
			Expect(err).NotTo(HaveOccurred())
			eg2File, err := os.ReadFile(absoluteFilePath)
			Expect(err).NotTo(HaveOccurred())
			Expect(eg2File).To(Equal(eg1File))
		})

		It("should pull a gzip entry to memory and serve it in proxy mode", func() {
			path := "/compression-test/proxy-mode/pull-memory"

			By("Rendering the page via EG1 without push")
			response1 := testEnv.RequestViaEG1(path, "compression-proxy-initial")
			Expect(response1.Error).To(BeNil())
			Expect(response1.StatusCode).To(Equal(200))
			Expect(response1.Headers.Get("EC-Source")).To(Equal(compressionSourceRender))

			cacheKey := compressionMetaKey(normalizer, path)
			metadata, err := testEnv.GetRedisMetadata(cacheKey)
			Expect(err).To(BeNil())
			filePath := metadata["file_path"]
			Expect(filePath).To(HaveSuffix(types.ExtGzip))
			Expect(testEnv.GetEGIDs(cacheKey)).To(Equal([]string{"eg1"}))

			By("Requesting via EG2 (replicate_on_pull=false: pull to memory)")
			response2 := testEnv.RequestViaEG2(path, "compression-proxy-eg2")
			Expect(response2.Error).To(BeNil())
			Expect(response2.StatusCode).To(Equal(200))
			Expect(response2.Headers.Get("EC-Source")).To(Equal(compressionSourceCache))
			Expect(response2.Body).To(Equal(response1.Body))

			By("Verifying EG2 kept no copy")
			Consistently(func() []string {
				ids, _ := testEnv.GetEGIDs(cacheKey)
				return ids
			}, "1s", "200ms").Should(Equal([]string{"eg1"}))
			_, statErr := os.Stat(egStorageFile(2, filePath))
			Expect(os.IsNotExist(statErr)).To(BeTrue(), "EG2 should not store a proxy-mode pull")
		})
	})

	Context("Pull endpoint", Serial, func() {
		It("should answer a default Go client with the stored bytes of gzip and raw entries", func() {
			By("Rendering a large page on EG1 without push")
			gzipPath := "/compression-pull-only/pull-endpoint-gzip"
			Expect(testEnv.RequestViaEG1(gzipPath, "compression-endpoint-gzip").StatusCode).To(Equal(200))
			gzipKey := compressionMetaKey(normalizer, gzipPath)
			gzipMeta, err := testEnv.GetRedisMetadata(gzipKey)
			Expect(err).To(BeNil())
			Expect(gzipMeta["file_path"]).To(HaveSuffix(types.ExtGzip))

			By("Pulling the gzip entry")
			expectPulledAsStored(gzipKey, gzipMeta["file_path"])

			By("Rendering a page under the compression threshold")
			rawPath := "/static/test.html"
			Expect(testEnv.RequestViaEG1(rawPath, "compression-endpoint-raw").StatusCode).To(Equal(200))
			rawKey := compressionMetaKey(normalizer, rawPath)
			rawMeta, err := testEnv.GetRedisMetadata(rawKey)
			Expect(err).To(BeNil())
			Expect(metadataInt(rawMeta, "size")).To(BeNumerically("<", types.CompressionMinSize),
				"the fixture must stay under the compression threshold")
			Expect(rawMeta["file_path"]).To(HaveSuffix(compressionRawExt))

			By("Pulling the raw entry")
			expectPulledAsStored(rawKey, rawMeta["file_path"])
		})

		It("should answer a default Go client with the stored bytes of a snappy entry", func() {
			By("Restarting EG1 with snappy storage")
			DeferCleanup(func() {
				By("Restarting EG1 with gzip storage again")
				restartEG1With(types.CompressionGzip)
			})
			restartEG1With(types.CompressionSnappy)

			By("Rendering a large page on EG1 without push")
			path := "/compression-pull-only/pull-endpoint-snappy"
			response1 := testEnv.RequestViaEG1(path, "compression-endpoint-snappy")
			Expect(response1.StatusCode).To(Equal(200))
			cacheKey := compressionMetaKey(normalizer, path)
			metadata, err := testEnv.GetRedisMetadata(cacheKey)
			Expect(err).To(BeNil())
			Expect(metadata["file_path"]).To(HaveSuffix(types.ExtSnappy))

			By("Pulling the snappy entry")
			expectPulledAsStored(cacheKey, metadata["file_path"])

			By("Serving the snappy entry on EG2, which stores gzip")
			response2 := testEnv.RequestViaEG2(path, "compression-endpoint-snappy-eg2")
			Expect(response2.StatusCode).To(Equal(200))
			Expect(response2.Headers.Get("EC-Source")).To(Equal(compressionSourceCache))
			Expect(response2.Body).To(Equal(response1.Body))
		})
	})

	Context("Backward Compatibility", Serial, func() {
		It("should handle mixed compression states in cluster", func() {
			By("Rendering a page via EG1 with compression")
			response1 := testEnv.RequestViaEG1("/compression-test/backward-compat", "compression-backward-initial")

			Expect(response1.Error).To(BeNil())
			Expect(response1.StatusCode).To(Equal(200))
			Expect(response1.Body).To(ContainSubstring("Compression Test Page"))

			cacheKey := compressionMetaKey(normalizer, "/compression-test/backward-compat")

			By("Waiting for push to complete")
			Eventually(func() int {
				egIDs, _ := testEnv.GetEGIDs(cacheKey)
				return len(egIDs)
			}, "3s", "200ms").Should(Equal(2))

			By("Verifying metadata file_path has compression extension")
			metadata, err := testEnv.GetRedisMetadata(cacheKey)
			Expect(err).To(BeNil())
			filePath := metadata["file_path"]
			Expect(filePath).To(HaveSuffix(types.ExtGzip))

			By("Making request from EG without local cache (EG3 if not in eg_ids)")
			egIDs, _ := testEnv.GetEGIDs(cacheKey)
			egIDMap := make(map[string]bool)
			for _, id := range egIDs {
				egIDMap[id] = true
			}

			var response3 *TestResponse
			if !egIDMap["eg3"] {
				response3 = testEnv.RequestViaEG3("/compression-test/backward-compat", "compression-backward-eg3")
			} else if !egIDMap["eg2"] {
				response3 = testEnv.RequestViaEG2("/compression-test/backward-compat", "compression-backward-eg2")
			} else {
				Skip("All EGs have cache, cannot test pull scenario")
			}

			Expect(response3.Error).To(BeNil())
			Expect(response3.StatusCode).To(Equal(200))
			Expect(response3.Headers.Get("EC-Source")).To(Equal(compressionSourceCache))

			By("Verifying pulled content matches original")
			Expect(response3.Body).To(Equal(response1.Body))
		})
	})

	Context("Compression Metadata Integrity", Serial, func() {
		It("should preserve size and disk_size through replication", func() {
			By("Making initial render request")
			response := testEnv.RequestViaEG1("/compression-test/metadata-test", "compression-metadata-test")

			Expect(response.Error).To(BeNil())
			Expect(response.StatusCode).To(Equal(200))

			By("Getting cache metadata")
			metadata, err := testEnv.GetRedisMetadata(compressionMetaKey(normalizer, "/compression-test/metadata-test"))
			Expect(err).To(BeNil())

			By("Verifying size is the page and disk_size the stored file")
			size := metadataInt(metadata, "size")
			diskSize := metadataInt(metadata, "disk_size")
			Expect(size).To(Equal(int64(len(response.Body))))
			Expect(size).To(BeNumerically(">=", types.CompressionMinSize))
			Expect(diskSize).To(BeNumerically("<", size),
				"disk_size should be smaller than size for compressed content")

			filePath := metadata["file_path"]
			Expect(filePath).To(HaveSuffix(types.ExtGzip))
			fileInfo, err := os.Stat(egStorageFile(1, filePath))
			Expect(err).NotTo(HaveOccurred())
			Expect(fileInfo.Size()).To(Equal(diskSize))
		})
	})
})
