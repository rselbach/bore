package config

import (
	"crypto/subtle"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/BurntSushi/toml"
	"github.com/rselbach/bore/internal/auth"
)

const (
	DefaultPath        = "bore.toml"
	DefaultControlPath = "/_bore/tunnel"
)

type Config struct {
	Server  ServerConfig   `toml:"server"`
	Limits  LimitsConfig   `toml:"limits"`
	Clients []ClientConfig `toml:"clients"`
	Path    string         `toml:"-"`
}

type ServerConfig struct {
	Listen         string   `toml:"listen"`
	BaseDomain     string   `toml:"base_domain"`
	ControlPath    string   `toml:"control_path"`
	TLSCheckPath   string   `toml:"tls_check_path"`
	TrustedProxies []string `toml:"trusted_proxies"`
}

type LimitsConfig struct {
	MaxRequestBody                 string `toml:"max_request_body"`
	RequestTimeout                 string `toml:"request_timeout"`
	TunnelIdleTimeout              string `toml:"tunnel_idle_timeout"`
	MaxConcurrentRequestsPerTunnel int    `toml:"max_concurrent_requests_per_tunnel"`
}

type ClientConfig struct {
	Name       string   `toml:"name"`
	TokenHash  string   `toml:"token_hash"`
	TokenEnv   string   `toml:"token_env"`
	Subdomains []string `toml:"subdomains"`
}

func Default() Config {
	return Config{
		Server: ServerConfig{
			Listen:      "127.0.0.1:8080",
			ControlPath: DefaultControlPath,
		},
		Limits: LimitsConfig{
			MaxRequestBody:                 "25mb",
			RequestTimeout:                 "60s",
			TunnelIdleTimeout:              "30s",
			MaxConcurrentRequestsPerTunnel: 32,
		},
	}
}

func LoadFile(path string) (*Config, error) {
	cfg := Default()
	cfg.Path = path

	meta, err := toml.DecodeFile(path, &cfg)
	if err != nil {
		return nil, fmt.Errorf("load config %q: %w", path, err)
	}

	if undecoded := meta.Undecoded(); len(undecoded) > 0 {
		keys := make([]string, 0, len(undecoded))
		for _, key := range undecoded {
			keys = append(keys, key.String())
		}
		return nil, fmt.Errorf("unknown config key(s): %s", strings.Join(keys, ", "))
	}

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("validate config %q: %w", path, err)
	}

	return &cfg, nil
}

func (c *Config) Validate() error {
	c.applyDefaultsAndNormalize()

	var errs []error

	if err := validateListenAddress(c.Server.Listen); err != nil {
		errs = append(errs, fmt.Errorf("server.listen: %w", err))
	}
	if !ValidDomain(c.Server.BaseDomain) {
		errs = append(errs, fmt.Errorf("server.base_domain must be a valid domain name"))
	}
	if !ValidControlPath(c.Server.ControlPath) {
		errs = append(errs, fmt.Errorf("server.control_path must start with / and must not be /"))
	}
	if c.Server.TLSCheckPath != "" && !ValidControlPath(c.Server.TLSCheckPath) {
		errs = append(errs, fmt.Errorf("server.tls_check_path must start with / and must not be /"))
	}
	for i, proxy := range c.Server.TrustedProxies {
		if !ValidTrustedProxy(proxy) {
			errs = append(errs, fmt.Errorf("server.trusted_proxies[%d] must be an IP address or CIDR prefix", i))
		}
	}
	if _, err := ParseByteSize(c.Limits.MaxRequestBody); err != nil {
		errs = append(errs, fmt.Errorf("limits.max_request_body: %w", err))
	}
	if _, err := ParseNonNegativeDuration(c.Limits.RequestTimeout); err != nil {
		errs = append(errs, fmt.Errorf("limits.request_timeout: %w", err))
	}
	if _, err := ParseNonNegativeDuration(c.Limits.TunnelIdleTimeout); err != nil {
		errs = append(errs, fmt.Errorf("limits.tunnel_idle_timeout: %w", err))
	}
	if c.Limits.MaxConcurrentRequestsPerTunnel <= 0 {
		errs = append(errs, fmt.Errorf("limits.max_concurrent_requests_per_tunnel must be greater than 0"))
	}
	if len(c.Clients) == 0 {
		errs = append(errs, fmt.Errorf("at least one [[clients]] entry is required"))
	}

	seenClientNames := map[string]struct{}{}
	seenTokenHashes := map[string]string{}
	seenSubdomainOwners := map[string]string{}
	for i := range c.Clients {
		client := &c.Clients[i]
		prefix := fmt.Sprintf("clients[%d]", i)

		if client.Name == "" {
			errs = append(errs, fmt.Errorf("%s.name is required", prefix))
		} else if _, ok := seenClientNames[client.Name]; ok {
			errs = append(errs, fmt.Errorf("%s.name %q is duplicated", prefix, client.Name))
		} else {
			seenClientNames[client.Name] = struct{}{}
		}

		hasHash := strings.TrimSpace(client.TokenHash) != ""
		hasEnv := strings.TrimSpace(client.TokenEnv) != ""
		switch {
		case hasHash && hasEnv:
			errs = append(errs, fmt.Errorf("%s must set only one of token_hash or token_env", prefix))
		case !hasHash && !hasEnv:
			errs = append(errs, fmt.Errorf("%s must set token_hash or token_env", prefix))
		case hasHash && !ValidTokenHash(client.TokenHash):
			errs = append(errs, fmt.Errorf("%s.token_hash must use sha256:<64 hex chars>", prefix))
		case hasEnv && !ValidEnvName(client.TokenEnv):
			errs = append(errs, fmt.Errorf("%s.token_env must be a valid environment variable name", prefix))
		}
		if hasHash && ValidTokenHash(client.TokenHash) {
			if owner, ok := seenTokenHashes[client.TokenHash]; ok {
				errs = append(errs, fmt.Errorf("%s.token_hash duplicates %s.token_hash", prefix, owner))
			} else {
				seenTokenHashes[client.TokenHash] = prefix
			}
		}

		if len(client.Subdomains) == 0 {
			errs = append(errs, fmt.Errorf("%s.subdomains must include at least one subdomain or *", prefix))
		}

		seenSubdomains := map[string]struct{}{}
		for _, subdomain := range client.Subdomains {
			switch {
			case subdomain == "*":
			case ValidSubdomainLabel(subdomain):
			default:
				errs = append(errs, fmt.Errorf("%s.subdomains contains invalid subdomain %q", prefix, subdomain))
			}

			if _, ok := seenSubdomains[subdomain]; ok {
				errs = append(errs, fmt.Errorf("%s.subdomains contains duplicate entry %q", prefix, subdomain))
			}
			seenSubdomains[subdomain] = struct{}{}

			if subdomain != "*" && ValidSubdomainLabel(subdomain) {
				if owner, ok := seenSubdomainOwners[subdomain]; ok {
					errs = append(errs, fmt.Errorf("%s.subdomains contains %q already assigned to %s", prefix, subdomain, owner))
				} else {
					seenSubdomainOwners[subdomain] = prefix
				}
			}
		}
	}

	return errors.Join(errs...)
}

// VerifyToken checks whether token matches a configured client and returns
// the subdomains that client is allowed to claim. It compares against
// stored token_hash values and, for token_env entries, the current
// environment variable value.
func (c *Config) VerifyToken(token string) (subdomains []string, ok bool) {
	if token == "" {
		return nil, false
	}

	for i := range c.Clients {
		client := &c.Clients[i]
		if client.verifyToken(token) {
			subs := make([]string, len(client.Subdomains))
			copy(subs, client.Subdomains)
			return subs, true
		}
	}
	return nil, false
}

func (c ClientConfig) verifyToken(token string) bool {
	if c.TokenHash != "" {
		return auth.VerifyTokenHash(token, c.TokenHash)
	}
	if c.TokenEnv != "" {
		envToken := strings.TrimSpace(os.Getenv(c.TokenEnv))
		if envToken == "" {
			return false
		}
		tokenHash := auth.HashToken(token)
		envHash := auth.HashToken(envToken)
		return subtle.ConstantTimeCompare([]byte(tokenHash), []byte(envHash)) == 1
	}
	return false
}

func (c *Config) AllowsSubdomain(subdomain string) bool {
	subdomain = normalizeHostname(subdomain)
	if !ValidSubdomainLabel(subdomain) {
		return false
	}

	for _, client := range c.Clients {
		if client.AllowsSubdomain(subdomain) {
			return true
		}
	}
	return false
}

func (c *Config) applyDefaultsAndNormalize() {
	defaults := Default()

	if strings.TrimSpace(c.Server.Listen) == "" {
		c.Server.Listen = defaults.Server.Listen
	}
	if strings.TrimSpace(c.Server.ControlPath) == "" {
		c.Server.ControlPath = defaults.Server.ControlPath
	}
	if strings.TrimSpace(c.Limits.MaxRequestBody) == "" {
		c.Limits.MaxRequestBody = defaults.Limits.MaxRequestBody
	}
	if strings.TrimSpace(c.Limits.RequestTimeout) == "" {
		c.Limits.RequestTimeout = defaults.Limits.RequestTimeout
	}
	if strings.TrimSpace(c.Limits.TunnelIdleTimeout) == "" {
		c.Limits.TunnelIdleTimeout = defaults.Limits.TunnelIdleTimeout
	}
	if c.Limits.MaxConcurrentRequestsPerTunnel == 0 {
		c.Limits.MaxConcurrentRequestsPerTunnel = defaults.Limits.MaxConcurrentRequestsPerTunnel
	}

	c.Server.Listen = strings.TrimSpace(c.Server.Listen)
	c.Server.BaseDomain = normalizeHostname(c.Server.BaseDomain)
	c.Server.ControlPath = strings.TrimSpace(c.Server.ControlPath)
	c.Server.TLSCheckPath = strings.TrimSpace(c.Server.TLSCheckPath)
	for i := range c.Server.TrustedProxies {
		c.Server.TrustedProxies[i] = strings.TrimSpace(c.Server.TrustedProxies[i])
	}
	c.Limits.MaxRequestBody = strings.ToLower(strings.TrimSpace(c.Limits.MaxRequestBody))
	c.Limits.RequestTimeout = strings.TrimSpace(c.Limits.RequestTimeout)
	c.Limits.TunnelIdleTimeout = strings.TrimSpace(c.Limits.TunnelIdleTimeout)

	for i := range c.Clients {
		client := &c.Clients[i]
		client.Name = strings.TrimSpace(client.Name)
		client.TokenHash = strings.ToLower(strings.TrimSpace(client.TokenHash))
		client.TokenEnv = strings.TrimSpace(client.TokenEnv)
		for j := range client.Subdomains {
			client.Subdomains[j] = normalizeHostname(client.Subdomains[j])
		}
	}
}

func (c ClientConfig) AllowsSubdomain(subdomain string) bool {
	subdomain = normalizeHostname(subdomain)
	if !ValidSubdomainLabel(subdomain) {
		return false
	}

	for _, allowed := range c.Subdomains {
		if allowed == "*" || allowed == subdomain {
			return true
		}
	}
	return false
}

func ValidDomain(domain string) bool {
	domain = normalizeHostname(domain)
	if domain == "" || strings.ContainsAny(domain, "/:") {
		return false
	}

	labels := strings.Split(domain, ".")
	for _, label := range labels {
		if !validDNSLabel(label) {
			return false
		}
	}
	return true
}

func ValidSubdomainLabel(label string) bool {
	label = normalizeHostname(label)
	return label != "*" && !strings.Contains(label, ".") && validDNSLabel(label)
}

func ValidTokenHash(hash string) bool {
	hash = strings.ToLower(strings.TrimSpace(hash))
	if !strings.HasPrefix(hash, "sha256:") {
		return false
	}

	hexDigest := strings.TrimPrefix(hash, "sha256:")
	if len(hexDigest) != 64 {
		return false
	}

	for _, r := range hexDigest {
		if !unicode.IsDigit(r) && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}

func ValidEnvName(name string) bool {
	if name == "" {
		return false
	}

	for i, r := range name {
		switch {
		case r == '_':
		case r >= 'A' && r <= 'Z':
		case r >= 'a' && r <= 'z':
		case i > 0 && r >= '0' && r <= '9':
		default:
			return false
		}
	}
	return true
}

func ParseByteSize(raw string) (int64, error) {
	raw = strings.ToLower(strings.TrimSpace(raw))
	if raw == "" {
		return 0, fmt.Errorf("value is required")
	}

	numberPart := raw
	multiplier := int64(1)

	units := []struct {
		suffix     string
		multiplier int64
	}{
		{"gb", 1024 * 1024 * 1024},
		{"mb", 1024 * 1024},
		{"kb", 1024},
		{"g", 1024 * 1024 * 1024},
		{"m", 1024 * 1024},
		{"k", 1024},
		{"b", 1},
	}

	for _, unit := range units {
		if strings.HasSuffix(raw, unit.suffix) {
			numberPart = strings.TrimSpace(strings.TrimSuffix(raw, unit.suffix))
			multiplier = unit.multiplier
			break
		}
	}

	value, err := strconv.ParseInt(numberPart, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("must be an integer byte size with optional b, kb, mb, or gb suffix")
	}
	if value <= 0 {
		return 0, fmt.Errorf("must be greater than 0")
	}
	if value > (1<<63-1)/multiplier {
		return 0, fmt.Errorf("is too large")
	}

	return value * multiplier, nil
}

func ParseNonNegativeDuration(raw string) (time.Duration, error) {
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, err
	}
	if d < 0 {
		return 0, fmt.Errorf("must be greater than or equal to 0")
	}
	return d, nil
}

func validateListenAddress(addr string) error {
	if addr == "" {
		return fmt.Errorf("is required")
	}

	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("must be in host:port format: %w", err)
	}
	if port == "" {
		return fmt.Errorf("port is required")
	}
	if _, err := net.LookupPort("tcp", port); err != nil {
		return fmt.Errorf("invalid port %q: %w", port, err)
	}
	return nil
}

func ValidControlPath(path string) bool {
	return strings.HasPrefix(path, "/") && path != "/"
}

func ValidTrustedProxy(value string) bool {
	value = strings.TrimSpace(value)
	if value == "" {
		return false
	}
	if _, err := netip.ParseAddr(value); err == nil {
		return true
	}
	if _, err := netip.ParsePrefix(value); err == nil {
		return true
	}
	return false
}

func validDNSLabel(label string) bool {
	if label == "" || len(label) > 63 {
		return false
	}
	if label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}

	for _, r := range label {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '-':
		default:
			return false
		}
	}
	return true
}

// ExtractSubdomain returns the single-label subdomain from host if it
// is a valid subdomain of baseDomain.
func ExtractSubdomain(host, baseDomain string) (string, bool) {
	host = stripPort(host)
	host = normalizeHostname(host)
	baseDomain = normalizeHostname(baseDomain)

	if host == "" || baseDomain == "" || host == baseDomain {
		return "", false
	}

	suffix := "." + baseDomain
	if !strings.HasSuffix(host, suffix) {
		return "", false
	}

	subdomain := strings.TrimSuffix(host, suffix)
	if subdomain == "" || strings.Contains(subdomain, ".") {
		return "", false
	}
	if !ValidSubdomainLabel(subdomain) {
		return "", false
	}

	return subdomain, true
}

func stripPort(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return host
}

func normalizeHostname(value string) string {
	return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(value)), ".")
}
