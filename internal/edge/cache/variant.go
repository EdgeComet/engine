package cache

import (
	"fmt"

	"github.com/edgecomet/engine/pkg/types"
)

// ContentEncodingGzip is the Content-Encoding token of a body sent as stored gzip bytes.
const ContentEncodingGzip = "gzip"

// ErrStoredSizeMismatch wraps ErrDecompression, so it is counted as a decode error.
var ErrStoredSizeMismatch = fmt.Errorf("%w: stored size differs from disk_size", ErrDecompression)

// Variant is a response body and the encoding it is sent with.
type Variant struct {
	Body               []byte
	ContentEncoding    string // empty for identity
	VaryAcceptEncoding bool   // the same entry goes out gzip or identity depending on Accept-Encoding
}

// IdentityVariant sends body unchanged, without Vary.
func IdentityVariant(body []byte) Variant {
	return Variant{Body: body}
}

// Negotiate reports whether a body stored under algorithm goes out as stored (gzip only) and whether it varies.
func Negotiate(serveEncoded bool, acceptEncoding []byte, algorithm string) (sendStored, vary bool) {
	if !serveEncoded || algorithm != types.CompressionGzip {
		return false, false
	}
	return AcceptsGzip(acceptEncoding), true
}

// SelectVariant picks a hit's body; stored bytes sent as-is must be disk_size long.
func SelectVariant(serveEncoded bool, acceptEncoding, stored []byte, metadata *CacheMetadata) (Variant, error) {
	sendStored, vary := Negotiate(serveEncoded, acceptEncoding, DetectAlgorithmFromPath(metadata.FilePath))
	if sendStored {
		if int64(len(stored)) != metadata.DiskSize {
			return Variant{}, fmt.Errorf("%w: read %d bytes, disk_size %d", ErrStoredSizeMismatch, len(stored), metadata.DiskSize)
		}
		return Variant{Body: stored, ContentEncoding: ContentEncodingGzip, VaryAcceptEncoding: true}, nil
	}

	decoded, err := Decompress(stored, metadata.FilePath)
	if err != nil {
		return Variant{}, err
	}
	return Variant{Body: decoded, VaryAcceptEncoding: vary}, nil
}
