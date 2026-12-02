package sharding_test

import (
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/edgecomet/engine/internal/common/hash"
	"github.com/edgecomet/engine/pkg/types"
	"github.com/edgecomet/engine/tests/acceptance/sharding/testutil"
)

const (
	encodingGzip          = "gzip"
	acceptGzipBrotli      = "gzip, br"
	varyAcceptEncoding    = "Accept-Encoding"
	shardingEventTimeout  = 10 * time.Second
	shardingEventInterval = 100 * time.Millisecond
	wireRequestTimeout    = 60 * time.Second
	wireUserAgent         = "Googlebot/2.1 (+http://www.google.com/bot.html)"
)

type wireResponse struct {
	Header        http.Header
	StatusCode    int
	ContentLength int64
	Body          []byte
}

var wireClient = &http.Client{
	Timeout:   wireRequestTimeout,
	Transport: &http.Transport{DisableCompression: true},
}

// wireRequest asks egBaseURL for path with Accept-Encoding: gzip and reads the body as sent.
func wireRequest(egBaseURL, path, requestID string) *wireResponse {
	target := egBaseURL + "/render?url=" + url.QueryEscape(testEnv.Config.TestPagesURL()+path)
	req, err := http.NewRequest(http.MethodGet, target, nil)
	Expect(err).NotTo(HaveOccurred())
	req.Header.Set("X-Render-Key", testEnv.Config.Test.ValidAPIKey)
	req.Header.Set("User-Agent", wireUserAgent)
	req.Header.Set("Accept-Encoding", acceptGzipBrotli)
	req.Header.Set(types.HeaderRequestID, requestID)

	resp, err := wireClient.Do(req)
	Expect(err).NotTo(HaveOccurred())
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	Expect(err).NotTo(HaveOccurred())
	return &wireResponse{Header: resp.Header, StatusCode: resp.StatusCode, ContentLength: resp.ContentLength, Body: body}
}

// expectStoredGzip checks a hit sent as the entry's gzip bytes and returns the decoded page.
func expectStoredGzip(resp *wireResponse, metadata map[string]string) string {
	Expect(resp.StatusCode).To(Equal(http.StatusOK))
	Expect(resp.Header.Get("EC-Source")).To(Equal(compressionSourceCache))
	Expect(resp.Header.Get("Content-Encoding")).To(Equal(encodingGzip))
	Expect(resp.Header.Values("Vary")).To(Equal([]string{varyAcceptEncoding}))
	Expect(resp.ContentLength).To(Equal(metadataInt(metadata, "disk_size")))
	return string(gunzip(resp.Body))
}

// eg2PageSize reads page_size of EG2's event for a response, matched by its request ID.
func eg2PageSize(resp *wireResponse) int64 {
	requestID := resp.Header.Get(types.HeaderRequestID)
	Expect(requestID).NotTo(BeEmpty())
	logPath := testutil.EventLogPath(filepath.Join(testEnv.TempConfigDir, "eg2"))
	var pageSize int64
	Eventually(func() (bool, error) {
		size, found, err := testutil.FindPageSize(logPath, requestID)
		pageSize = size
		return found, err
	}, shardingEventTimeout, shardingEventInterval).Should(BeTrue(), "EG2 should log request %s", requestID)
	return pageSize
}

var _ = Describe("Serve Encoded Pulled Hits", Serial, func() {
	var normalizer *hash.URLNormalizer

	BeforeEach(func() {
		normalizer = hash.NewURLNormalizer()
	})

	renderOnEG1 := func(path, requestID string) (*TestResponse, map[string]string) {
		rendered := testEnv.RequestViaEG1(path, requestID)
		Expect(rendered.Error).NotTo(HaveOccurred())
		Expect(rendered.StatusCode).To(Equal(http.StatusOK))
		Expect(rendered.Headers.Get("EC-Source")).To(Equal(compressionSourceRender))

		cacheKey := compressionMetaKey(normalizer, path)
		Expect(testEnv.GetEGIDs(cacheKey)).To(Equal([]string{"eg1"}))
		metadata, err := testEnv.GetRedisMetadata(cacheKey)
		Expect(err).NotTo(HaveOccurred())
		Expect(metadata["file_path"]).To(HaveSuffix(types.ExtGzip))
		return rendered, metadata
	}

	It("should send a hit pulled to memory as the holder's gzip bytes", func() {
		path := "/compression-test/proxy-mode/wire-memory"
		rendered, metadata := renderOnEG1(path, "serve-encoded-memory-initial")

		hit := wireRequest(testEnv.Config.EG2BaseURL(), path, "serve-encoded-memory-eg2")

		Expect(expectStoredGzip(hit, metadata)).To(Equal(rendered.Body))
		Expect(eg2PageSize(hit)).To(Equal(metadataInt(metadata, "size")), "page_size is the decoded size")
	})

	It("should send a hit pulled and stored as the holder's gzip bytes", func() {
		path := "/compression-pull-only/wire-stored"
		rendered, metadata := renderOnEG1(path, "serve-encoded-stored-initial")

		hit := wireRequest(testEnv.Config.EG2BaseURL(), path, "serve-encoded-stored-eg2")

		Expect(expectStoredGzip(hit, metadata)).To(Equal(rendered.Body))
		Expect(eg2PageSize(hit)).To(Equal(metadataInt(metadata, "size")), "page_size is the decoded size")

		By("Serving the stored copy from EG2's disk the same way")
		cacheKey := compressionMetaKey(normalizer, path)
		Eventually(func() []string {
			ids, _ := testEnv.GetEGIDs(cacheKey)
			return ids
		}, "3s", "200ms").Should(ContainElement("eg2"))
		local := wireRequest(testEnv.Config.EG2BaseURL(), path, "serve-encoded-stored-local")
		Expect(expectStoredGzip(local, metadata)).To(Equal(rendered.Body))
	})
})
