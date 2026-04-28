package client

import (
	"io"
	"log"
	"net/http"
	"net/url"
	"testing"
)

func TestNewValidatesURLs(t *testing.T) {
	tests := []struct {
		name        string
		serverURL   string
		controlPath string
		localURL    string
		wantErr     bool
	}{
		{
			name:        "valid",
			serverURL:   "https://dev.example.com",
			controlPath: "/_bore/tunnel",
			localURL:    "http://localhost:3000",
		},
		{
			name:        "localhost http allowed",
			serverURL:   "http://localhost:8080",
			controlPath: "/_bore/tunnel",
			localURL:    "http://localhost:3000",
		},
		{
			name:        "loopback http allowed",
			serverURL:   "http://127.0.0.1:8080",
			controlPath: "/_bore/tunnel",
			localURL:    "http://localhost:3000",
		},
		{
			name:        "remote http rejected",
			serverURL:   "http://dev.example.com",
			controlPath: "/_bore/tunnel",
			localURL:    "http://localhost:3000",
			wantErr:     true,
		},
		{
			name:        "server missing host",
			serverURL:   "https://",
			controlPath: "/_bore/tunnel",
			localURL:    "http://localhost:3000",
			wantErr:     true,
		},
		{
			name:        "server unsupported scheme",
			serverURL:   "ftp://dev.example.com",
			controlPath: "/_bore/tunnel",
			localURL:    "http://localhost:3000",
			wantErr:     true,
		},
		{
			name:        "local missing host",
			serverURL:   "https://dev.example.com",
			controlPath: "/_bore/tunnel",
			localURL:    "http:///app",
			wantErr:     true,
		},
		{
			name:        "local unsupported scheme",
			serverURL:   "https://dev.example.com",
			controlPath: "/_bore/tunnel",
			localURL:    "file:///tmp/app.sock",
			wantErr:     true,
		},
		{
			name:        "control path missing slash",
			serverURL:   "https://dev.example.com",
			controlPath: "_bore/tunnel",
			localURL:    "http://localhost:3000",
			wantErr:     true,
		},
		{
			name:        "control path root",
			serverURL:   "https://dev.example.com",
			controlPath: "/",
			localURL:    "http://localhost:3000",
			wantErr:     true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := NewWithControlPath(tc.serverURL, tc.controlPath, "app", tc.localURL, "token", log.New(io.Discard, "", 0))
			if tc.wantErr && err == nil {
				t.Fatal("NewWithControlPath returned nil error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("NewWithControlPath returned error: %v", err)
			}
		})
	}
}

func TestNewAllowsRemoteHTTPWithInsecureOptIn(t *testing.T) {
	_, err := NewWithControlPathAllowInsecure("http://dev.example.com", "/_bore/tunnel", "app", "http://localhost:3000", "token", true, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("NewWithControlPathAllowInsecure returned error: %v", err)
	}
}

func TestLocalHTTPClientIgnoresEnvironmentProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("http_proxy", "http://127.0.0.1:1")

	cl := newLocalHTTPClient()
	reqURL, err := url.Parse("http://example.com")
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	req := &http.Request{URL: reqURL}

	transport, ok := cl.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport = %T, want *http.Transport", cl.Transport)
	}
	if transport.Proxy != nil {
		proxyURL, err := transport.Proxy(req)
		if err != nil {
			t.Fatalf("Proxy returned error: %v", err)
		}
		if proxyURL != nil {
			t.Fatalf("proxy URL = %v, want nil", proxyURL)
		}
	}
}
