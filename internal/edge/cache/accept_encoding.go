package cache

import (
	"bytes"
)

const (
	codingGzip     = "gzip"
	codingWildcard = "*"
	qParamName     = "q"
	qMaxDecimals   = 3
)

// AcceptsGzip: "gzip" or "*" with q > 0; an explicit gzip entry beats "*", a malformed q is 0.
func AcceptsGzip(acceptEncoding []byte) bool {
	gzipListed, gzipAccepted := false, true
	wildcardAccepted := false

	for _, element := range bytes.Split(acceptEncoding, []byte{','}) {
		coding, params, _ := bytes.Cut(element, []byte{';'})
		coding = bytes.TrimSpace(coding)
		accepted := qValuePositive(params)

		switch {
		case bytes.EqualFold(coding, []byte(codingGzip)):
			gzipListed = true
			gzipAccepted = gzipAccepted && accepted
		case bytes.Equal(coding, []byte(codingWildcard)):
			wildcardAccepted = wildcardAccepted || accepted
		}
	}

	if gzipListed {
		return gzipAccepted
	}
	return wildcardAccepted
}

// qValuePositive reads the q parameter of one Accept-Encoding element; absent means 1.
func qValuePositive(params []byte) bool {
	for _, param := range bytes.Split(params, []byte{';'}) {
		name, value, found := bytes.Cut(param, []byte{'='})
		if !found || !bytes.EqualFold(bytes.TrimSpace(name), []byte(qParamName)) {
			continue
		}
		q, ok := parseQValue(bytes.TrimSpace(value))
		return ok && q
	}
	return true
}

// parseQValue reports whether an RFC 9110 qvalue ("0" ["." 0*3DIGIT] / "1" ["." 0*3"0"]) is above zero.
func parseQValue(value []byte) (positive, ok bool) {
	if len(value) == 0 {
		return false, false
	}
	intPart, fraction, _ := bytes.Cut(value, []byte{'.'})
	if len(intPart) != 1 || len(fraction) > qMaxDecimals {
		return false, false
	}

	switch intPart[0] {
	case '1':
		for _, digit := range fraction {
			if digit != '0' {
				return false, false
			}
		}
		return true, true
	case '0':
		positive = false
		for _, digit := range fraction {
			if digit < '0' || digit > '9' {
				return false, false
			}
			if digit != '0' {
				positive = true
			}
		}
		return positive, true
	default:
		return false, false
	}
}
