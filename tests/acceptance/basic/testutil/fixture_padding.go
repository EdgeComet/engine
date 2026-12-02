package testutil

import (
	"net/http"
	"strconv"
	"strings"
)

// Fixture query parameters: pad grows a body past the compression threshold, vary and etag set those headers.
const (
	PadQueryParam  = "pad"
	VaryQueryParam = "vary"
	ETagQueryParam = "etag"

	paddingField  = "padding"
	paddingPhrase = "padding that pushes the body past the compression threshold. "
	maxPadBytes   = 64 * 1024
)

// paddingFor returns pad bytes of text, or nothing when the request asks for none.
func paddingFor(r *http.Request) string {
	size, err := strconv.Atoi(r.URL.Query().Get(PadQueryParam))
	if err != nil || size <= 0 {
		return ""
	}
	size = min(size, maxPadBytes)
	return strings.Repeat(paddingPhrase, size/len(paddingPhrase)+1)[:size]
}
