package httpheaders

import (
	"net/http"
	"testing"
)

func TestCopyForwardedStripsHopByHopHeaders(t *testing.T) {
	src := http.Header{
		"Connection":          {"X-Request-ID, x-debug"},
		"Keep-Alive":          {"timeout=5"},
		"Proxy-Authenticate":  {"Basic"},
		"Proxy-Authorization": {"Basic secret"},
		"Te":                  {"trailers"},
		"Trailer":             {"Expires"},
		"Transfer-Encoding":   {"chunked"},
		"Upgrade":             {"websocket"},
		"X-Debug":             {"remove"},
		"X-Request-Id":        {"remove"},
		"Content-Type":        {"text/plain"},
	}

	dst := http.Header{}
	CopyForwarded(dst, src)

	if got := dst.Get("Content-Type"); got != "text/plain" {
		t.Fatalf("Content-Type = %q, want text/plain", got)
	}

	for _, name := range []string{
		"Connection",
		"Keep-Alive",
		"Proxy-Authenticate",
		"Proxy-Authorization",
		"TE",
		"Trailer",
		"Transfer-Encoding",
		"Upgrade",
		"X-Debug",
		"X-Request-ID",
	} {
		if got := dst.Values(name); len(got) != 0 {
			t.Fatalf("%s copied as %v, want absent", name, got)
		}
	}
}

func TestCloneForwardedDoesNotAliasValues(t *testing.T) {
	src := http.Header{"X-Test": {"one"}}

	dst := CloneForwarded(src)
	src["X-Test"][0] = "two"

	if got := dst.Get("X-Test"); got != "one" {
		t.Fatalf("X-Test = %q, want one", got)
	}
}
