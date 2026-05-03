package client

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestConfigRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("BORE_CONFIG", path)

	want := Config{
		ServerURL:   "https://bore.rselbach.com",
		AccessToken: "token",
		ExpiresAt:   time.Now().UTC().Add(time.Hour).Truncate(time.Second),
	}
	if err := SaveConfig(want); err != nil {
		t.Fatal(err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("config mode = %v, want 0600", got)
	}

	got, err := LoadConfig()
	if err != nil {
		t.Fatal(err)
	}
	if got.ServerURL != want.ServerURL || got.AccessToken != want.AccessToken || !got.ExpiresAt.Equal(want.ExpiresAt) {
		t.Fatalf("config = %#v, want %#v", got, want)
	}
}

func TestLoadConfigMissing(t *testing.T) {
	t.Setenv("BORE_CONFIG", filepath.Join(t.TempDir(), "missing.json"))

	_, err := LoadConfig()
	if !errors.Is(err, ErrNotLoggedIn) {
		t.Fatalf("err = %v, want ErrNotLoggedIn", err)
	}
}
