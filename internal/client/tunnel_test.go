package client

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/rselbach/bore/internal/tunnel"
)

func TestWebsocketURL(t *testing.T) {
	tests := map[string]string{
		"https://bore.rselbach.com": "wss://bore.rselbach.com/api/tunnels/connect",
		"http://localhost:3000":     "ws://localhost:3000/api/tunnels/connect",
	}
	for in, want := range tests {
		got, err := websocketURL(in, "/api/tunnels/connect")
		if err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("websocketURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRequestFromFramePreservesHostAndBodyMetadata(t *testing.T) {
	req, err := requestFromFrame(tunnel.Frame{
		Method:        http.MethodPost,
		URL:           "/submit?x=1",
		Proto:         "HTTP/1.1",
		Header:        http.Header{"Content-Type": []string{"text/plain"}},
		Host:          "abc123.bore.rselbach.com",
		ContentLength: 5,
	}, io.NopCloser(strings.NewReader("hello")))
	if err != nil {
		t.Fatal(err)
	}

	if req.Method != http.MethodPost {
		t.Fatalf("method = %q", req.Method)
	}
	if req.URL.RequestURI() != "/submit?x=1" {
		t.Fatalf("url = %q", req.URL.RequestURI())
	}
	if req.Host != "abc123.bore.rselbach.com" {
		t.Fatalf("host = %q", req.Host)
	}
	if req.ContentLength != 5 || !hasRequestBody(tunnel.Frame{ContentLength: 5}) {
		t.Fatalf("body metadata not preserved")
	}
}
