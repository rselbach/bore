package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bore.toml")
	err := os.WriteFile(path, []byte(`
[server]
base_domain = "dev.example.com"

[[clients]]
name = "laptop"
token_hash = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
subdomains = ["app", "webhook"]
`), 0o600)
	if err != nil {
		t.Fatalf("write config: %v", err)
	}

	cfg, err := LoadFile(path)
	if err != nil {
		t.Fatalf("LoadFile returned error: %v", err)
	}

	if cfg.Server.Listen != "127.0.0.1:8080" {
		t.Fatalf("Server.Listen = %q, want default", cfg.Server.Listen)
	}
	if cfg.Server.ControlPath != DefaultControlPath {
		t.Fatalf("Server.ControlPath = %q, want %q", cfg.Server.ControlPath, DefaultControlPath)
	}
	if !cfg.AllowsSubdomain("app") {
		t.Fatal("AllowsSubdomain(app) = false, want true")
	}
	if cfg.AllowsSubdomain("other") {
		t.Fatal("AllowsSubdomain(other) = true, want false")
	}
}

func TestLoadFileRejectsUnknownKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "bore.toml")
	err := os.WriteFile(path, []byte(`
[server]
base_domain = "dev.example.com"
unknown = true

[[clients]]
name = "laptop"
token_env = "BORE_TOKEN"
subdomains = ["*"]
`), 0o600)
	if err != nil {
		t.Fatalf("write config: %v", err)
	}

	_, err = LoadFile(path)
	if err == nil {
		t.Fatal("LoadFile returned nil error for unknown key")
	}
	if !strings.Contains(err.Error(), "unknown config key") {
		t.Fatalf("error = %v, want unknown config key", err)
	}
}

func TestWildcardSubdomain(t *testing.T) {
	cfg := Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Clients = []ClientConfig{
		{
			Name:       "default",
			TokenEnv:   "BORE_TOKEN",
			Subdomains: []string{"*"},
		},
	}

	if err := cfg.Validate(); err != nil {
		t.Fatalf("Validate returned error: %v", err)
	}
	if !cfg.AllowsSubdomain("anything") {
		t.Fatal("AllowsSubdomain(anything) = false, want true")
	}
	if cfg.AllowsSubdomain("not.valid") {
		t.Fatal("AllowsSubdomain(not.valid) = true, want false")
	}
}

func TestValidateRejectsDuplicateTokenHash(t *testing.T) {
	hash := "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	cfg := Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Clients = []ClientConfig{
		{
			Name:       "one",
			TokenHash:  hash,
			Subdomains: []string{"app"},
		},
		{
			Name:       "two",
			TokenHash:  hash,
			Subdomains: []string{"api"},
		},
	}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate returned nil error")
	}
	if !strings.Contains(err.Error(), "token_hash duplicates") {
		t.Fatalf("error = %v, want duplicate token_hash", err)
	}
}

func TestValidateRejectsDuplicateConcreteSubdomainAcrossClients(t *testing.T) {
	cfg := Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Clients = []ClientConfig{
		{
			Name:       "one",
			TokenHash:  "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			Subdomains: []string{"app"},
		},
		{
			Name:       "two",
			TokenHash:  "sha256:abcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcdefabcd",
			Subdomains: []string{"app"},
		},
	}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate returned nil error")
	}
	if !strings.Contains(err.Error(), `already assigned`) {
		t.Fatalf("error = %v, want duplicate subdomain", err)
	}
}

func TestExtractSubdomain(t *testing.T) {
	tests := []struct {
		name       string
		host       string
		baseDomain string
		want       string
		wantOK     bool
	}{
		{
			name:       "subdomain",
			host:       "app.dev.example.com",
			baseDomain: "dev.example.com",
			want:       "app",
			wantOK:     true,
		},
		{
			name:       "subdomain with port",
			host:       "app.dev.example.com:443",
			baseDomain: "dev.example.com",
			want:       "app",
			wantOK:     true,
		},
		{
			name:       "base domain",
			host:       "dev.example.com",
			baseDomain: "dev.example.com",
			wantOK:     false,
		},
		{
			name:       "nested subdomain",
			host:       "one.two.dev.example.com",
			baseDomain: "dev.example.com",
			wantOK:     false,
		},
		{
			name:       "different domain",
			host:       "app.example.com",
			baseDomain: "dev.example.com",
			wantOK:     false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, gotOK := ExtractSubdomain(tc.host, tc.baseDomain)
			if gotOK != tc.wantOK {
				t.Fatalf("ok = %v, want %v", gotOK, tc.wantOK)
			}
			if got != tc.want {
				t.Fatalf("subdomain = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestParseByteSize(t *testing.T) {
	tests := map[string]int64{
		"1":    1,
		"2b":   2,
		"3kb":  3 * 1024,
		"4mb":  4 * 1024 * 1024,
		"5gb":  5 * 1024 * 1024 * 1024,
		" 6M ": 6 * 1024 * 1024,
	}

	for raw, want := range tests {
		got, err := ParseByteSize(raw)
		if err != nil {
			t.Fatalf("ParseByteSize(%q) returned error: %v", raw, err)
		}
		if got != want {
			t.Fatalf("ParseByteSize(%q) = %d, want %d", raw, got, want)
		}
	}
}

func TestParseNonNegativeDuration(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{name: "positive", raw: "5s"},
		{name: "zero", raw: "0"},
		{name: "negative", raw: "-1s", wantErr: true},
		{name: "invalid", raw: "not-a-duration", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := ParseNonNegativeDuration(tc.raw)
			if tc.wantErr && err == nil {
				t.Fatal("ParseNonNegativeDuration returned nil error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("ParseNonNegativeDuration returned error: %v", err)
			}
		})
	}
}

func TestValidateRejectsNegativeDurations(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{
			name: "request timeout",
			mutate: func(cfg *Config) {
				cfg.Limits.RequestTimeout = "-1s"
			},
			want: "limits.request_timeout",
		},
		{
			name: "tunnel idle timeout",
			mutate: func(cfg *Config) {
				cfg.Limits.TunnelIdleTimeout = "-1s"
			},
			want: "limits.tunnel_idle_timeout",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Default()
			cfg.Server.BaseDomain = "dev.example.com"
			cfg.Clients = []ClientConfig{
				{
					Name:       "test",
					TokenEnv:   "BORE_TOKEN",
					Subdomains: []string{"app"},
				},
			}
			tc.mutate(&cfg)

			err := cfg.Validate()
			if err == nil {
				t.Fatal("Validate returned nil error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want field %q", err, tc.want)
			}
		})
	}
}

func TestValidTrustedProxy(t *testing.T) {
	tests := []struct {
		value string
		want  bool
	}{
		{value: "127.0.0.1", want: true},
		{value: "10.0.0.0/8", want: true},
		{value: "::1", want: true},
		{value: "", want: false},
		{value: "not-an-ip", want: false},
		{value: "10.0.0.0/not-a-prefix", want: false},
	}

	for _, tc := range tests {
		t.Run(tc.value, func(t *testing.T) {
			if got := ValidTrustedProxy(tc.value); got != tc.want {
				t.Fatalf("ValidTrustedProxy(%q) = %v, want %v", tc.value, got, tc.want)
			}
		})
	}
}

func TestValidateRejectsInvalidTLSCheckPath(t *testing.T) {
	cfg := Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Server.TLSCheckPath = "tls_check"
	cfg.Clients = []ClientConfig{
		{
			Name:       "test",
			TokenEnv:   "BORE_TOKEN",
			Subdomains: []string{"app"},
		},
	}

	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate returned nil error")
	}
	if !strings.Contains(err.Error(), "server.tls_check_path") {
		t.Fatalf("error = %v, want server.tls_check_path", err)
	}
}

func TestVerifyTokenEnv(t *testing.T) {
	token := "bor_dev_test_token_env"

	cfg := Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Clients = []ClientConfig{
		{
			Name:       "test",
			TokenEnv:   "BORE_TEST_TOKEN",
			Subdomains: []string{"app"},
		},
	}

	t.Setenv("BORE_TEST_TOKEN", token)

	subs, ok := cfg.VerifyToken(token)
	if !ok {
		t.Fatal("VerifyToken returned false for matching token_env")
	}
	if len(subs) != 1 || subs[0] != "app" {
		t.Fatalf("subdomains = %v, want [app]", subs)
	}

	_, ok = cfg.VerifyToken("wrong-token")
	if ok {
		t.Fatal("VerifyToken returned true for wrong token")
	}
}

func TestVerifyTokenEnvEmpty(t *testing.T) {
	cfg := Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Clients = []ClientConfig{
		{
			Name:       "test",
			TokenEnv:   "BORE_NONEXISTENT_TOKEN",
			Subdomains: []string{"app"},
		},
	}

	_, ok := cfg.VerifyToken("any-token")
	if ok {
		t.Fatal("VerifyToken returned true when env var is unset")
	}
}
