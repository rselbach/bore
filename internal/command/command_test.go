package command

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunConfigValidate(t *testing.T) {
	configPath := writeTestConfig(t)

	var stdout, stderr bytes.Buffer
	code := Run([]string{"config", "validate", "-config", configPath}, "test-version", &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Config is valid") {
		t.Fatalf("stdout = %q, want validation message", stdout.String())
	}
}

func TestRunTokenGenerate(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run([]string{"token", "generate"}, "test-version", &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0; stderr: %s", code, stderr.String())
	}

	output := stdout.String()
	for _, want := range []string{"Token:", "bor_dev_", `token_hash = "sha256:`} {
		if !strings.Contains(output, want) {
			t.Fatalf("stdout = %q, want %q", output, want)
		}
	}
}

func TestRunConnectReportsMissingRequiredFlags(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run([]string{"connect"}, "test-version", &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "-server is required") {
		t.Fatalf("stderr = %q, want missing server error", stderr.String())
	}
}

func TestRunConnectRejectsRemoteHTTPWithoutInsecure(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run([]string{
		"connect",
		"-server", "http://dev.example.com",
		"-subdomain", "app",
		"-local", "http://localhost:3000",
		"-token", "bor_dev_test",
	}, "test-version", &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "plain HTTP") {
		t.Fatalf("stderr = %q, want plain HTTP error", stderr.String())
	}
}

func TestRunServerServeReportsMissingConfig(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := Run([]string{"server", "serve", "-config", filepath.Join(t.TempDir(), "missing.toml")}, "test-version", &stdout, &stderr)
	if code != 1 {
		t.Fatalf("exit code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "load config") {
		t.Fatalf("stderr = %q, want load config error", stderr.String())
	}
}

func writeTestConfig(t *testing.T) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "bore.toml")
	err := os.WriteFile(path, []byte(`
[server]
base_domain = "dev.example.com"

[[clients]]
name = "test"
token_hash = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
subdomains = ["app"]
`), 0o600)
	if err != nil {
		t.Fatalf("write config: %v", err)
	}
	return path
}
