package config

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

type Config struct {
	HTTPAddr           string
	BaseDomain         string
	PublicScheme       string
	DatabasePath       string
	GitHubClientID     string
	GitHubClientSecret string
	GitHubAllowedUsers map[string]struct{}
	CookieName         string
	CookieSecure       bool
	DeviceCodeTTL      time.Duration
	TokenTTL           time.Duration
	SessionTTL         time.Duration
}

func Load() (Config, error) {
	cfg := Config{
		HTTPAddr:      env("BORE_HTTP_ADDR", ":3000"),
		BaseDomain:    strings.ToLower(strings.TrimSpace(env("BORE_BASE_DOMAIN", "bore.rselbach.com"))),
		PublicScheme:  env("BORE_PUBLIC_SCHEME", "https"),
		DatabasePath:  env("BORE_DATABASE_PATH", "bore.db"),
		CookieName:    env("BORE_COOKIE_NAME", "bore_session"),
		CookieSecure:  envBool("BORE_COOKIE_SECURE", true),
		DeviceCodeTTL: 10 * time.Minute,
		TokenTTL:      30 * 24 * time.Hour,
		SessionTTL:    30 * 24 * time.Hour,
	}

	cfg.GitHubClientID = strings.TrimSpace(os.Getenv("BORE_GITHUB_CLIENT_ID"))
	cfg.GitHubClientSecret = strings.TrimSpace(os.Getenv("BORE_GITHUB_CLIENT_SECRET"))
	cfg.GitHubAllowedUsers = parseAllowedUsers(os.Getenv("BORE_GITHUB_ALLOWED_USERS"))

	var missing []string
	if cfg.BaseDomain == "" {
		missing = append(missing, "BORE_BASE_DOMAIN")
	}
	if cfg.GitHubClientID == "" {
		missing = append(missing, "BORE_GITHUB_CLIENT_ID")
	}
	if cfg.GitHubClientSecret == "" {
		missing = append(missing, "BORE_GITHUB_CLIENT_SECRET")
	}
	if len(cfg.GitHubAllowedUsers) == 0 {
		missing = append(missing, "BORE_GITHUB_ALLOWED_USERS")
	}
	if len(missing) > 0 {
		return Config{}, fmt.Errorf("missing required env vars: %s", strings.Join(missing, ", "))
	}

	if cfg.PublicScheme != "https" && cfg.PublicScheme != "http" {
		return Config{}, errors.New("BORE_PUBLIC_SCHEME must be http or https")
	}

	return cfg, nil
}

func (c Config) PublicURL(path string) string {
	if path == "" || path[0] != '/' {
		path = "/" + path
	}
	return c.PublicScheme + "://" + c.BaseDomain + path
}

func (c Config) TunnelURL(tunnelID string) string {
	return c.PublicScheme + "://" + tunnelID + "." + c.BaseDomain
}

func env(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}

func envBool(key string, fallback bool) bool {
	value := strings.ToLower(strings.TrimSpace(os.Getenv(key)))
	switch value {
	case "":
		return fallback
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return fallback
	}
}

func parseAllowedUsers(raw string) map[string]struct{} {
	allowed := make(map[string]struct{})
	for _, part := range strings.Split(raw, ",") {
		user := strings.ToLower(strings.TrimSpace(part))
		if user != "" {
			allowed[user] = struct{}{}
		}
	}
	return allowed
}
