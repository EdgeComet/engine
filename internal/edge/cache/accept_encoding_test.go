package cache

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestAcceptsGzip(t *testing.T) {
	tests := []struct {
		header string
		want   bool
	}{
		{"gzip", true},
		{"GZIP", true},
		{"gzip, br", true},
		{"br,gzip", true},
		{"gzip;q=1.0, br", true},
		{"br", false},
		{"*", true},
		{"*;q=0", false},
		{"gzip;q=0", false},
		{"gzip;q=0.5", true},
		{"identity", false},
		{"", false},
		{"  gzip  ", true},
		{"br ,\tgzip ; q=0.8", true},
		{"gzip ;q = 0.5", true},
		{"gzip;Q=0.5", true},
		{"gzip;q=0.000", false},
		{"gzip;q=0.001", true},
		{"gzip;q=1", true},
		{"gzip;q=1.", true},
		{"gzip;q=1.000", true},
		{"gzip;q=1.001", false},
		{"gzip;q=1.5", false},
		{"gzip;q=0.0001", false},
		{"gzip;q=.5", false},
		{"gzip;q=", false},
		{"gzip;q=abc", false},
		{"gzip;q=-1", false},
		{"gzip;q=0, *", false},
		{"*, gzip;q=0", false},
		{"gzip;q=0, *;q=1", false},
		{"br, *", true},
		{"br, *;q=0.1", true},
		{"identity, *;q=0", false},
		{"gzip, gzip;q=0", false},
		{"x-gzip", false},
		{"gzipx", false},
		{",,gzip,", true},
		{"deflate, gzip;level=9", true},
	}

	for _, tt := range tests {
		t.Run(tt.header, func(t *testing.T) {
			assert.Equal(t, tt.want, AcceptsGzip([]byte(tt.header)))
		})
	}
}
