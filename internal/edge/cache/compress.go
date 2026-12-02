package cache

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/klauspost/compress/gzip"
	"github.com/klauspost/compress/snappy"
	"github.com/pierrec/lz4/v4"

	"github.com/edgecomet/engine/pkg/types"
)

// ErrDecompression is returned when cache decompression fails.
// Use errors.Is(err, ErrDecompression) to check for decompression errors.
var ErrDecompression = errors.New("decompression failed")

// gzipLevel is fixed: klauspost's DefaultCompression is level 5, not 6.
const gzipLevel = 6

type codecFuncs struct {
	encode func([]byte) ([]byte, error)
	decode func([]byte) ([]byte, error)
}

// codecs holds the encoder and decoder of every types.CompressionCodecs entry.
var codecs = map[string]codecFuncs{
	types.CompressionSnappy: {encode: encodeSnappy, decode: decodeSnappy},
	types.CompressionLZ4:    {encode: encodeLZ4, decode: decodeLZ4},
	types.CompressionGzip:   {encode: encodeGzip, decode: decodeGzip},
}

// A level-6 writer allocates several hundred KB of match tables, so writers and readers are reused.
var (
	gzipWriterPool sync.Pool
	gzipReaderPool sync.Pool
)

// Compress compresses content using the specified algorithm.
// Returns compressed bytes, file extension, and error.
// Content below CompressionMinSize, "none", "" and an unknown algorithm return the original with an empty extension.
func Compress(content []byte, algorithm string) ([]byte, string, error) {
	if len(content) < types.CompressionMinSize {
		return content, "", nil
	}

	funcs, ok := codecs[algorithm]
	if !ok {
		return content, "", nil
	}

	compressed, err := funcs.encode(content)
	if err != nil {
		return nil, "", fmt.Errorf("%s compression failed: %w", algorithm, err)
	}
	return compressed, GetCompressionExt(algorithm), nil
}

// Decompress decompresses content based on file path extension.
// Returns original content if not compressed or extension not recognized.
// A decode failure wraps ErrDecompression.
func Decompress(content []byte, filePath string) ([]byte, error) {
	algorithm := DetectAlgorithmFromPath(filePath)
	funcs, ok := codecs[algorithm]
	if !ok {
		return content, nil
	}

	decompressed, err := funcs.decode(content)
	if err != nil {
		return nil, fmt.Errorf("%s %w: %w", algorithm, ErrDecompression, err)
	}
	return decompressed, nil
}

// GetCompressionExt returns the file extension for an algorithm.
func GetCompressionExt(algorithm string) string {
	for _, codec := range types.CompressionCodecs {
		if codec.Algorithm == algorithm {
			return codec.Ext
		}
	}
	return ""
}

// DetectAlgorithmFromPath returns the compression algorithm from file path.
func DetectAlgorithmFromPath(filePath string) string {
	for _, codec := range types.CompressionCodecs {
		if strings.HasSuffix(filePath, codec.Ext) {
			return codec.Algorithm
		}
	}
	return types.CompressionNone
}

// IsCompressed returns true if the file path indicates compression.
func IsCompressed(filePath string) bool {
	return DetectAlgorithmFromPath(filePath) != types.CompressionNone
}

func encodeSnappy(content []byte) ([]byte, error) {
	return snappy.Encode(nil, content), nil
}

func decodeSnappy(content []byte) ([]byte, error) {
	return snappy.Decode(nil, content)
}

// encodeLZ4 writes the lz4 frame format, which embeds the content size.
func encodeLZ4(content []byte) ([]byte, error) {
	var buf bytes.Buffer
	w := lz4.NewWriter(&buf)
	if _, err := w.Write(content); err != nil {
		w.Close()
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func decodeLZ4(content []byte) ([]byte, error) {
	return io.ReadAll(lz4.NewReader(bytes.NewReader(content)))
}

func encodeGzip(content []byte) ([]byte, error) {
	var buf bytes.Buffer
	zw, _ := gzipWriterPool.Get().(*gzip.Writer)
	if zw == nil {
		var err error
		if zw, err = gzip.NewWriterLevel(&buf, gzipLevel); err != nil {
			return nil, err
		}
	} else {
		zw.Reset(&buf)
	}

	if _, err := zw.Write(content); err != nil {
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	gzipWriterPool.Put(zw)
	return buf.Bytes(), nil
}

func decodeGzip(content []byte) ([]byte, error) {
	src := bytes.NewReader(content)
	zr, _ := gzipReaderPool.Get().(*gzip.Reader)
	if zr == nil {
		var err error
		if zr, err = gzip.NewReader(src); err != nil {
			return nil, err
		}
	} else if err := zr.Reset(src); err != nil {
		return nil, err
	}

	var out bytes.Buffer
	if _, err := out.ReadFrom(zr); err != nil {
		return nil, err
	}
	if err := zr.Close(); err != nil {
		return nil, err
	}
	gzipReaderPool.Put(zr)
	return out.Bytes(), nil
}
