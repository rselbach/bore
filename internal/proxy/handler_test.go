package proxy_test

import (
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/rselbach/bore/internal/config"
	"github.com/rselbach/bore/internal/proxy"
	"github.com/rselbach/bore/internal/tunnel"
)

func newTestHandler(t *testing.T, baseDomain string, clients []config.ClientConfig) http.Handler {
	t.Helper()

	cfg := config.Default()
	cfg.Server.BaseDomain = baseDomain
	cfg.Clients = clients

	registry := tunnel.NewRegistry()
	handler, err := proxy.NewHandler(&cfg, registry, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create handler: %v", err)
	}
	return handler
}

func TestUnknownSubdomainReturnsNotFound(t *testing.T) {
	handler := newTestHandler(t, "dev.example.com", nil)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	req, _ := http.NewRequest("GET", ts.URL+"/hello", nil)
	req.Host = "unknown.dev.example.com"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusNotFound)
	}
}

func TestDirectBaseDomainReturnsNotFound(t *testing.T) {
	handler := newTestHandler(t, "dev.example.com", nil)
	ts := httptest.NewServer(handler)
	defer ts.Close()

	req, _ := http.NewRequest("GET", ts.URL+"/hello", nil)
	req.Host = "dev.example.com"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusNotFound)
	}
}

func TestOfflineTunnelReturnsBadGateway(t *testing.T) {
	handler := newTestHandler(t, "dev.example.com", []config.ClientConfig{
		{Name: "test", TokenEnv: "BORE_TOKEN", Subdomains: []string{"app"}},
	})
	ts := httptest.NewServer(handler)
	defer ts.Close()

	req, _ := http.NewRequest("GET", ts.URL+"/hello", nil)
	req.Host = "app.dev.example.com"
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want %d", resp.StatusCode, http.StatusBadGateway)
	}
}
