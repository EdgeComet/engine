package acceptance_test

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/edgecomet/engine/pkg/types"
	"github.com/edgecomet/engine/tests/acceptance/basic/testutil"
)

const (
	encodingGzip           = "gzip"
	acceptGzipBrotli       = "gzip, br"
	acceptIdentity         = "identity"
	headerContentEncoding  = "Content-Encoding"
	headerVary             = "Vary"
	headerETag             = "ETag"
	headerContentType      = "Content-Type"
	varyAcceptEncoding     = "Accept-Encoding"
	originVary             = "User-Agent"
	originETag             = "page-v1"
	sourceRenderStale      = "render_stale"
	sourceBypassStale      = "bypass_stale"
	sourceBypassCache      = "bypass_cache"
	sourceBypass           = "bypass"
	contentTypeJSON        = "application/json"
	encodingPadBytes       = 3000
	encodingStaleAge       = 3 * time.Second
	originFailureStatus    = 500
	wireRequestTimeout     = 60 * time.Second
	wireGooglebotUserAgent = "Googlebot/2.1 (+http://www.google.com/bot.html)"
)

// wireResponse is a response as it crossed the wire: no transparent decoding.
type wireResponse struct {
	StatusCode    int
	Header        http.Header
	ContentLength int64
	Body          []byte
}

var wireClient = &http.Client{
	Timeout:   wireRequestTimeout,
	Transport: &http.Transport{DisableCompression: true},
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

// wireRender requests path through the gateway at baseURL. An empty acceptEncoding sends no header.
func wireRender(baseURL, method, path, acceptEncoding string) *wireResponse {
	target := baseURL + "/render?url=" + url.QueryEscape(testEnv.Config.TestPagesURL()+path)
	req, err := http.NewRequest(method, target, nil)
	Expect(err).NotTo(HaveOccurred())
	req.Header.Set("X-Render-Key", testEnv.Config.Test.ValidAPIKey)
	req.Header.Set("User-Agent", wireGooglebotUserAgent)
	if acceptEncoding != "" {
		req.Header.Set("Accept-Encoding", acceptEncoding)
	}

	resp, err := wireClient.Do(req)
	Expect(err).NotTo(HaveOccurred())
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	Expect(err).NotTo(HaveOccurred())
	Expect(resp.Uncompressed).To(BeFalse())
	return &wireResponse{StatusCode: resp.StatusCode, Header: resp.Header, ContentLength: resp.ContentLength, Body: body}
}

func wireSuite(method, path, acceptEncoding string) *wireResponse {
	return wireRender(testEnv.Config.EGBaseURL(), method, path, acceptEncoding)
}

func gunzipWire(body []byte) string {
	Expect(len(body)).To(BeNumerically(">", len(gzipMagic)))
	Expect(body[:len(gzipMagic)]).To(Equal(gzipMagic), "the body should be gzip bytes")
	zr, err := gzip.NewReader(bytes.NewReader(body))
	Expect(err).NotTo(HaveOccurred())
	decoded, err := io.ReadAll(zr)
	Expect(err).NotTo(HaveOccurred())
	return string(decoded)
}

// expectGzipWire checks a body sent as the stored gzip file and returns it decoded.
func expectGzipWire(resp *wireResponse, metadata map[string]string) string {
	Expect(resp.StatusCode).To(Equal(http.StatusOK))
	Expect(resp.Header.Get(headerContentEncoding)).To(Equal(encodingGzip))
	Expect(resp.Header.Values(headerVary)).To(Equal([]string{varyAcceptEncoding}))
	Expect(resp.ContentLength).To(Equal(compressionMetadataInt(metadata, "disk_size")))
	return gunzipWire(resp.Body)
}

// expectIdentityWire checks a plain body and whether the response says it varies on Accept-Encoding.
func expectIdentityWire(resp *wireResponse, varies bool) {
	Expect(resp.StatusCode).To(Equal(http.StatusOK))
	Expect(resp.Header.Get(headerContentEncoding)).To(BeEmpty())
	Expect(resp.ContentLength).To(Equal(int64(len(resp.Body))))
	if varies {
		Expect(resp.Header.Values(headerVary)).To(Equal([]string{varyAcceptEncoding}))
	} else {
		Expect(resp.Header.Values(headerVary)).To(BeEmpty())
	}
}

// pageSizeOf reads page_size from the suite gateway's event for a response.
func pageSizeOf(resp *wireResponse) int64 {
	return eventForResponse(&TestResponse{Headers: resp.Header}).PageSize
}

// gzipEntryOf returns the stored entry of path and checks its file is gzip.
func gzipEntryOf(path string) map[string]string {
	metadata := compressionCacheMetadata(path)
	Expect(metadata["file_path"]).To(HaveSuffix(types.ExtGzip), "the entry should be stored as gzip")
	return metadata
}

func paddedPath(path string) string {
	return fmt.Sprintf("%s&%s=%d", path, testutil.PadQueryParam, encodingPadBytes)
}

var _ = Describe("Serve Encoded Cache Hits", Serial, func() {
	Context("with a gzip entry on the wire", func() {
		It("should send the stored gzip bytes to a gzip client and plain HTML otherwise", func() {
			path := compressionPagePath + "wire-gzip"

			By("Rendering and caching the page")
			rendered := testEnv.RequestRender(path)
			Expect(rendered.StatusCode).To(Equal(http.StatusOK))
			metadata := gzipEntryOf(path)
			stored := expectStoredAs(metadata, types.CompressionGzip)
			Expect(string(stored)).To(Equal(rendered.Body))

			By("Requesting the hit with Accept-Encoding: gzip, br")
			hit := wireSuite(http.MethodGet, path, acceptGzipBrotli)
			Expect(hit.Header.Get("EC-Source")).To(Equal(compressionSourceCache))
			Expect(expectGzipWire(hit, metadata)).To(Equal(rendered.Body))
			Expect(pageSizeOf(hit)).To(Equal(compressionMetadataInt(metadata, "size")), "page_size is the decoded size")

			for _, acceptEncoding := range []string{acceptIdentity, "", "gzip;q=0"} {
				By("Requesting the hit with Accept-Encoding '" + acceptEncoding + "'")
				plain := wireSuite(http.MethodGet, path, acceptEncoding)
				Expect(plain.Header.Get("EC-Source")).To(Equal(compressionSourceCache))
				expectIdentityWire(plain, true)
				Expect(string(plain.Body)).To(Equal(rendered.Body))
			}
		})

		It("should answer HEAD with the chosen variant's headers and no body", func() {
			path := compressionPagePath + "wire-head"
			Expect(testEnv.RequestRender(path).StatusCode).To(Equal(http.StatusOK))
			metadata := gzipEntryOf(path)

			By("HEAD with gzip")
			encoded := wireSuite(http.MethodHead, path, acceptGzipBrotli)
			Expect(encoded.StatusCode).To(Equal(http.StatusOK))
			Expect(encoded.Header.Get(headerContentEncoding)).To(Equal(encodingGzip))
			Expect(encoded.Header.Values(headerVary)).To(Equal([]string{varyAcceptEncoding}))
			Expect(encoded.ContentLength).To(Equal(compressionMetadataInt(metadata, "disk_size")))
			Expect(encoded.Body).To(BeEmpty())

			By("HEAD with identity")
			plain := wireSuite(http.MethodHead, path, acceptIdentity)
			Expect(plain.StatusCode).To(Equal(http.StatusOK))
			Expect(plain.Header.Get(headerContentEncoding)).To(BeEmpty())
			Expect(plain.Header.Values(headerVary)).To(Equal([]string{varyAcceptEncoding}))
			Expect(plain.ContentLength).To(Equal(compressionMetadataInt(metadata, "size")))
			Expect(plain.Body).To(BeEmpty())
		})

		It("should append Accept-Encoding to the origin's Vary and weaken a strong ETag on gzip only", func() {
			path := fmt.Sprintf("%svary/page?%s=%s&%s=%s", compressionPagePath,
				testutil.VaryQueryParam, originVary, testutil.ETagQueryParam, originETag)
			strongETag := `"` + originETag + `"`

			By("Rendering a page whose origin sends Vary and ETag")
			rendered := testEnv.RequestRender(path)
			Expect(rendered.StatusCode).To(Equal(http.StatusOK))
			metadata := gzipEntryOf(path)
			Expect(metadata["headers"]).To(ContainSubstring(originVary))
			Expect(metadata["headers"]).To(ContainSubstring(originETag))

			By("Requesting the hit with gzip")
			encoded := wireSuite(http.MethodGet, path, acceptGzipBrotli)
			Expect(encoded.Header.Get(headerContentEncoding)).To(Equal(encodingGzip))
			Expect(encoded.Header.Values(headerVary)).To(Equal([]string{originVary + ", " + varyAcceptEncoding}))
			Expect(encoded.Header.Get(headerETag)).To(Equal("W/" + strongETag))
			Expect(gunzipWire(encoded.Body)).To(Equal(rendered.Body))

			By("Requesting the hit with identity")
			plain := wireSuite(http.MethodGet, path, acceptIdentity)
			Expect(plain.Header.Get(headerContentEncoding)).To(BeEmpty())
			Expect(plain.Header.Values(headerVary)).To(Equal([]string{originVary + ", " + varyAcceptEncoding}))
			Expect(plain.Header.Get(headerETag)).To(Equal(strongETag))
			Expect(string(plain.Body)).To(Equal(rendered.Body))
		})
	})

	Context("with entries that have one representation", func() {
		It("should send a sub-1 KB entry as plain HTML without Vary", func() {
			rendered := testEnv.RequestRender(compressionSmallPagePath)
			Expect(rendered.StatusCode).To(Equal(http.StatusOK))
			Expect(compressionCacheMetadata(compressionSmallPagePath)["file_path"]).To(HaveSuffix(".html"))

			hit := wireSuite(http.MethodGet, compressionSmallPagePath, acceptGzipBrotli)
			Expect(hit.Header.Get("EC-Source")).To(Equal(compressionSourceCache))
			expectIdentityWire(hit, false)
			Expect(string(hit.Body)).To(Equal(rendered.Body))
		})

		It("should send an entry written as snappy as plain HTML without Vary", func() {
			path := compressionPagePath + "wire-old-snappy"

			By("Writing the entry on a gateway that stores snappy")
			snappyGateway := startCompressionGateway(types.CompressionSnappy)
			DeferCleanup(snappyGateway.stop)
			rendered := snappyGateway.render(path)
			Expect(rendered.StatusCode).To(Equal(http.StatusOK))
			expectStoredAs(compressionCacheMetadata(path), types.CompressionSnappy)
			snappyGateway.stop()

			By("Requesting it from the suite gateway with gzip")
			hit := wireSuite(http.MethodGet, path, acceptGzipBrotli)
			Expect(hit.Header.Get("EC-Source")).To(Equal(compressionSourceCache))
			expectIdentityWire(hit, false)
			Expect(string(hit.Body)).To(Equal(rendered.Body))
		})
	})

	Context("with serve_encoded off", func() {
		It("should send a gzip entry as plain HTML without Vary or Content-Encoding", func() {
			path := compressionPagePath + "wire-serve-off"

			gateway := startGatewayWith(types.CompressionGzip, false)
			DeferCleanup(gateway.stop)
			rendered := gateway.render(path)
			Expect(rendered.StatusCode).To(Equal(http.StatusOK))
			gzipEntryOf(path)

			hit := wireRender(gateway.baseURL, http.MethodGet, path, acceptGzipBrotli)
			Expect(hit.Header.Get("EC-Source")).To(Equal(compressionSourceCache))
			expectIdentityWire(hit, false)
			Expect(string(hit.Body)).To(Equal(rendered.Body))
		})
	})

	Context("with stale and bypass entries", func() {
		It("should send a stale render entry as gzip", func() {
			path := paddedPath("/stale-test/default?test=gzip-stale")

			By("Caching the page")
			rendered := testEnv.RequestRender(path)
			Expect(rendered.StatusCode).To(Equal(http.StatusOK))
			metadata := gzipEntryOf(path)

			By("Making the entry stale and the origin fail")
			cacheKey, err := testEnv.GetCacheKey(testEnv.Config.TestPagesURL()+path, compressionDimension)
			Expect(err).NotTo(HaveOccurred())
			Expect(testEnv.MakeCacheStale(cacheKey, encodingStaleAge)).To(Succeed())
			Expect(testEnv.SetStatusOverride(path, originFailureStatus)).To(Succeed())

			stale := wireSuite(http.MethodGet, path, acceptGzipBrotli)
			Expect(stale.Header.Get("EC-Source")).To(Equal(sourceRenderStale))
			Expect(expectGzipWire(stale, metadata)).To(Equal(rendered.Body))
			Expect(pageSizeOf(stale)).To(Equal(compressionMetadataInt(metadata, "size")))
		})

		It("should send a stale bypass entry as gzip", func() {
			path := paddedPath("/bypass-stale-test/default?test=gzip-stale")

			By("Caching the bypass response")
			fetched := testEnv.RequestRender(path)
			Expect(fetched.StatusCode).To(Equal(http.StatusOK))
			Expect(fetched.Headers.Get("EC-Source")).To(Equal(sourceBypass))
			metadata := gzipEntryOf(path)

			By("Making the entry stale and the origin fail")
			cacheKey, err := testEnv.GetCacheKey(testEnv.Config.TestPagesURL()+path, compressionDimension)
			Expect(err).NotTo(HaveOccurred())
			Expect(testEnv.MakeCacheStale(cacheKey, encodingStaleAge)).To(Succeed())
			Expect(testEnv.SetStatusOverride(path, originFailureStatus)).To(Succeed())

			stale := wireSuite(http.MethodGet, path, acceptGzipBrotli)
			Expect(stale.Header.Get("EC-Source")).To(Equal(sourceBypassStale))
			Expect(stale.Header.Get(headerContentType)).To(HavePrefix(contentTypeJSON))
			Expect(expectGzipWire(stale, metadata)).To(Equal(fetched.Body))
			Expect(pageSizeOf(stale)).To(Equal(compressionMetadataInt(metadata, "size")))
		})

		It("should send a JSON bypass entry as gzip with its own content type", func() {
			path := paddedPath("/bypass-test/default?test=gzip-json")

			fetched := testEnv.RequestRender(path)
			Expect(fetched.StatusCode).To(Equal(http.StatusOK))
			metadata := gzipEntryOf(path)

			hit := wireSuite(http.MethodGet, path, acceptGzipBrotli)
			Expect(hit.Header.Get("EC-Source")).To(Equal(sourceBypassCache))
			Expect(hit.Header.Get(headerContentType)).To(HavePrefix(contentTypeJSON))
			Expect(expectGzipWire(hit, metadata)).To(Equal(fetched.Body))
			Expect(strconv.FormatInt(pageSizeOf(hit), 10)).To(Equal(metadata["size"]))
		})
	})
})

var _ = Describe("Serve Encoded Fresh Responses", Serial, func() {
	It("should send a cacheable bypass miss as the gzip bytes the following hit serves", func() {
		path := paddedPath("/bypass-test/default?test=fresh-gzip")

		miss := wireSuite(http.MethodGet, path, acceptGzipBrotli)
		Expect(miss.Header.Get("EC-Source")).To(Equal(sourceBypass))
		metadata := gzipEntryOf(path)
		missPage := expectGzipWire(miss, metadata)
		Expect(miss.Header.Get(headerContentType)).To(HavePrefix(contentTypeJSON))
		Expect(pageSizeOf(miss)).To(Equal(compressionMetadataInt(metadata, "size")), "page_size is the decoded size")

		hit := wireSuite(http.MethodGet, path, acceptGzipBrotli)
		Expect(hit.Header.Get("EC-Source")).To(Equal(sourceBypassCache))
		Expect(expectGzipWire(hit, metadata)).To(Equal(missPage))
	})

	It("should send a rendered miss as the gzip bytes the following hit serves", func() {
		path := compressionPagePath + "fresh-gzip"

		miss := wireSuite(http.MethodGet, path, acceptGzipBrotli)
		Expect(miss.Header.Get("EC-Source")).To(Equal(compressionSourceRender))
		metadata := gzipEntryOf(path)
		missPage := expectGzipWire(miss, metadata)
		Expect(missPage).To(ContainSubstring(compressionPageMarker))
		Expect(pageSizeOf(miss)).To(Equal(compressionMetadataInt(metadata, "size")), "page_size is the decoded size")

		hit := wireSuite(http.MethodGet, path, acceptGzipBrotli)
		Expect(hit.Header.Get("EC-Source")).To(Equal(compressionSourceCache))
		Expect(expectGzipWire(hit, metadata)).To(Equal(missPage))
	})

	It("should send a rendered miss to an identity client as plain HTML with Vary", func() {
		path := compressionPagePath + "fresh-identity"

		miss := wireSuite(http.MethodGet, path, acceptIdentity)
		Expect(miss.Header.Get("EC-Source")).To(Equal(compressionSourceRender))
		gzipEntryOf(path)
		expectIdentityWire(miss, true)
		Expect(string(miss.Body)).To(ContainSubstring(compressionPageMarker))
	})

	It("should send an uncacheable bypass response as plain bytes without Vary", func() {
		path := paddedPath("/bypass-test/ttl-zero?test=fresh-ttl-zero")

		miss := wireSuite(http.MethodGet, path, acceptGzipBrotli)
		Expect(miss.Header.Get("EC-Source")).To(Equal(sourceBypass))
		expectIdentityWire(miss, false)
		Expect(len(miss.Body)).To(BeNumerically(">", encodingPadBytes))
		Expect(pageSizeOf(miss)).To(Equal(int64(len(miss.Body))))
	})

	It("should send a sub-1 KB rendered miss as plain HTML without Vary", func() {
		path := "/static/simple.html?test=fresh-small"

		miss := wireSuite(http.MethodGet, path, acceptGzipBrotli)
		Expect(miss.Header.Get("EC-Source")).To(Equal(compressionSourceRender))
		expectIdentityWire(miss, false)
		Expect(compressionCacheMetadata(path)["file_path"]).To(HaveSuffix(".html"))
	})

	It("should send a cached redirect miss without Content-Encoding or Vary", func() {
		path := "/bypass-test/with-redirects?status=301&redirect_body=1&test=fresh-redirect"

		miss := wireSuite(http.MethodGet, path, acceptGzipBrotli)
		Expect(miss.StatusCode).To(Equal(http.StatusMovedPermanently))
		Expect(miss.Header.Get("EC-Source")).To(Equal(sourceBypass))
		Expect(miss.Header.Get(headerContentEncoding)).To(BeEmpty())
		Expect(miss.Header.Values(headerVary)).To(BeEmpty())
		Expect(compressionCacheMetadata(path)["disk_size"]).To(Equal("0"))
	})
})
