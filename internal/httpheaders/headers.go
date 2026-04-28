package httpheaders

import (
	"net/http"
	"strings"
)

// CloneForwarded returns a copy of src with hop-by-hop headers removed.
func CloneForwarded(src http.Header) http.Header {
	dst := make(http.Header, len(src))
	CopyForwarded(dst, src)
	return dst
}

// CopyForwarded copies src into dst, excluding hop-by-hop headers and headers
// named by Connection.
func CopyForwarded(dst, src http.Header) {
	skip := hopByHopNames(src)
	for k, vv := range src {
		if _, ok := skip[strings.ToLower(k)]; ok {
			continue
		}
		for _, v := range vv {
			dst.Add(k, v)
		}
	}
}

func hopByHopNames(h http.Header) map[string]struct{} {
	names := map[string]struct{}{
		"connection":          {},
		"keep-alive":          {},
		"proxy-authenticate":  {},
		"proxy-authorization": {},
		"te":                  {},
		"trailer":             {},
		"transfer-encoding":   {},
		"upgrade":             {},
	}

	for _, value := range h.Values("Connection") {
		for _, name := range strings.Split(value, ",") {
			name = strings.ToLower(strings.TrimSpace(name))
			if name != "" {
				names[name] = struct{}{}
			}
		}
	}
	return names
}
