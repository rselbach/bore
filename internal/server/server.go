// Package server implements the Bore HTTP server: WebSocket tunnel
// endpoint, public proxy, subdomain extraction, and graceful shutdown.
package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/rselbach/bore/internal/config"
	"github.com/rselbach/bore/internal/proxy"
	"github.com/rselbach/bore/internal/tunnel"
	"golang.org/x/time/rate"
)

const (
	// helloTimeout is how long the server waits for a hello message
	// after a WebSocket upgrade.
	helloTimeout   = 10 * time.Second
	authLimiterTTL = 15 * time.Minute
)

// Server is the Bore HTTP and tunnel server.
type Server struct {
	cfg            *config.Config
	logger         *log.Logger
	registry       *tunnel.Registry
	proxy          *proxy.Handler
	idleTimeout    time.Duration
	maxConcurrent  int
	authMu         sync.Mutex
	authLimiters   map[string]*authLimiterEntry
	trustedProxies []netip.Prefix
	now            func() time.Time
}

type authLimiterEntry struct {
	limiter  *rate.Limiter
	lastSeen time.Time
}

// New creates a Server from cfg.
func New(cfg *config.Config, logger *log.Logger) (*Server, error) {
	registry := tunnel.NewRegistry()

	proxyHandler, err := proxy.NewHandler(cfg, registry, logger)
	if err != nil {
		return nil, fmt.Errorf("create proxy handler: %w", err)
	}

	idleTimeout, err := config.ParseNonNegativeDuration(cfg.Limits.TunnelIdleTimeout)
	if err != nil {
		return nil, fmt.Errorf("parse tunnel_idle_timeout: %w", err)
	}

	trustedProxies, err := parseTrustedProxies(cfg.Server.TrustedProxies)
	if err != nil {
		return nil, err
	}

	return &Server{
		cfg:            cfg,
		logger:         logger,
		registry:       registry,
		proxy:          proxyHandler,
		idleTimeout:    idleTimeout,
		maxConcurrent:  cfg.Limits.MaxConcurrentRequestsPerTunnel,
		authLimiters:   make(map[string]*authLimiterEntry),
		trustedProxies: trustedProxies,
		now:            time.Now,
	}, nil
}

// ListenAndServe starts the HTTP server and blocks until ctx is
// cancelled, then shuts down gracefully.
func (s *Server) ListenAndServe(ctx context.Context) error {
	httpServer := &http.Server{
		Addr:              s.cfg.Server.Listen,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errc := make(chan error, 1)
	go func() {
		err := httpServer.ListenAndServe()
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		errc <- err
	}()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			return fmt.Errorf("shutdown server: %w", err)
		}
		return <-errc
	}
}

// Handler returns an http.Handler that routes control-path traffic to
// the WebSocket tunnel endpoint and all other traffic to the proxy.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(s.serveHTTP)
}

func (s *Server) serveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == s.cfg.Server.ControlPath {
		s.handleTunnel(w, r)
		return
	}
	if r.URL.Path == "/_bore/tls_check" {
		s.handleCheck(w, r)
		return
	}

	s.proxy.ServeHTTP(w, r)
}

// handleCheck validates whether a subdomain is configured on this server.
// Accepts a ?domain= query parameter. Returns 200 if the subdomain is
// configured, 400 if missing, 403 if unconfigured or invalid.
func (s *Server) handleCheck(w http.ResponseWriter, r *http.Request) {
	domain := r.URL.Query().Get("domain")
	if domain == "" {
		http.Error(w, "missing domain parameter", http.StatusBadRequest)
		return
	}

	subdomain, ok := config.ExtractSubdomain(domain, s.cfg.Server.BaseDomain)
	if !ok {
		http.Error(w, "invalid domain", http.StatusForbidden)
		return
	}

	if !s.cfg.AllowsSubdomain(subdomain) {
		http.Error(w, "subdomain not configured", http.StatusForbidden)
		return
	}

	w.WriteHeader(http.StatusOK)
}

// handleTunnel upgrades the connection to WebSocket, authenticates the
// client bearer token, reads the hello message, and registers the
// tunnel session for the claimed subdomain.
func (s *Server) handleTunnel(w http.ResponseWriter, r *http.Request) {
	// Extract and verify bearer token.
	token, ok := extractBearerToken(r)
	if !ok {
		http.Error(w, "Authorization: Bearer <token> required", http.StatusUnauthorized)
		return
	}

	// Rate limit auth attempts per client IP.
	ip := s.clientIP(r)
	if !s.allowAuth(ip) {
		http.Error(w, "Too many auth attempts", http.StatusTooManyRequests)
		return
	}

	allowedSubdomains, valid := s.cfg.VerifyToken(token)
	if !valid {
		s.logger.Printf("tunnel auth failed: invalid token")
		http.Error(w, "Invalid token", http.StatusUnauthorized)
		return
	}

	// Upgrade to WebSocket.
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		Subprotocols: []string{"bore-v1"},
	})
	if err != nil {
		s.logger.Printf("websocket upgrade failed: %v", err)
		return
	}
	conn.SetReadLimit(1 << 20)

	s.logger.Printf("tunnel connected from %s", r.RemoteAddr)

	// Read hello with timeout.
	helloCtx, helloCancel := context.WithTimeout(r.Context(), helloTimeout)
	defer helloCancel()

	hello, err := readHello(helloCtx, conn)
	if err != nil {
		s.logger.Printf("tunnel hello failed: %v", err)
		_ = sendError(context.Background(), conn, err.Error())
		conn.Close(websocket.StatusPolicyViolation, err.Error())
		return
	}

	// Validate subdomain claim.
	subdomain := strings.ToLower(strings.TrimSpace(hello.Subdomain))
	if !subdomainAllowed(subdomain, allowedSubdomains) {
		msg := fmt.Sprintf("subdomain %q is not allowed for this token", subdomain)
		s.logger.Printf("tunnel rejected: %s", msg)
		_ = sendError(context.Background(), conn, msg)
		conn.Close(websocket.StatusPolicyViolation, msg)
		return
	}

	if !config.ValidSubdomainLabel(subdomain) {
		msg := fmt.Sprintf("invalid subdomain %q", subdomain)
		s.logger.Printf("tunnel rejected: %s", msg)
		_ = sendError(context.Background(), conn, msg)
		conn.Close(websocket.StatusPolicyViolation, msg)
		return
	}

	// Send welcome.
	if err := sendWelcome(context.Background(), conn, subdomain); err != nil {
		s.logger.Printf("send welcome failed: %v", err)
		conn.Close(websocket.StatusInternalError, "welcome failed")
		return
	}

	// Register session and run subprotocol.
	sess := tunnel.NewSession(conn, s.logger, s.idleTimeout, s.maxConcurrent)
	s.registry.Register(subdomain, sess)
	defer s.registry.Remove(subdomain, sess)

	s.logger.Printf("tunnel active: %s => %s", subdomain, s.cfg.Server.BaseDomain)

	if err := sess.Subprotocol(); err != nil {
		s.logger.Printf("tunnel session ended: %v", err)
	}
}

func readHello(ctx context.Context, conn *websocket.Conn) (*tunnel.HelloMessage, error) {
	typ, data, err := conn.Read(ctx)
	if err != nil {
		return nil, fmt.Errorf("read hello: %w", err)
	}

	if typ != websocket.MessageText {
		return nil, fmt.Errorf("expected text message, got %v", typ)
	}

	var hello tunnel.HelloMessage
	if err := json.Unmarshal(data, &hello); err != nil {
		return nil, fmt.Errorf("unmarshal hello: %w", err)
	}

	if hello.Type != tunnel.TypeHello {
		return nil, fmt.Errorf("expected hello message, got %q", hello.Type)
	}

	return &hello, nil
}

func sendWelcome(ctx context.Context, conn *websocket.Conn, subdomain string) error {
	data, err := json.Marshal(tunnel.WelcomeMessage{
		Type:    tunnel.TypeWelcome,
		Version: tunnel.ProtocolVersion,
		Message: fmt.Sprintf("tunnel established for %s", subdomain),
	})
	if err != nil {
		return err
	}
	return conn.Write(ctx, websocket.MessageText, data)
}

func sendError(ctx context.Context, conn *websocket.Conn, msg string) error {
	data, err := json.Marshal(tunnel.ErrorMessage{
		Type:    tunnel.TypeError,
		Message: msg,
	})
	if err != nil {
		return err
	}
	return conn.Write(ctx, websocket.MessageText, data)
}

func (s *Server) clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}

	remote, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	if !s.isTrustedProxy(remote) {
		return remote.String()
	}

	for _, value := range r.Header.Values("X-Forwarded-For") {
		for _, part := range strings.Split(value, ",") {
			addr, err := netip.ParseAddr(strings.TrimSpace(part))
			if err == nil {
				return addr.String()
			}
		}
	}
	return remote.String()
}

func (s *Server) allowAuth(ip string) bool {
	now := s.now()

	s.authMu.Lock()
	defer s.authMu.Unlock()

	for key, entry := range s.authLimiters {
		if now.Sub(entry.lastSeen) > authLimiterTTL {
			delete(s.authLimiters, key)
		}
	}

	entry := s.authLimiters[ip]
	if entry == nil {
		entry = &authLimiterEntry{
			limiter: rate.NewLimiter(5, 20),
		}
		s.authLimiters[ip] = entry
	}
	entry.lastSeen = now
	return entry.limiter.Allow()
}

func (s *Server) isTrustedProxy(addr netip.Addr) bool {
	for _, prefix := range s.trustedProxies {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func parseTrustedProxies(values []string) ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if prefix, err := netip.ParsePrefix(value); err == nil {
			prefixes = append(prefixes, prefix.Masked())
			continue
		}
		addr, err := netip.ParseAddr(value)
		if err != nil {
			return nil, fmt.Errorf("parse trusted proxy %q: %w", value, err)
		}
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return prefixes, nil
}

func extractBearerToken(r *http.Request) (string, bool) {
	auth := r.Header.Get("Authorization")
	if auth == "" || !strings.HasPrefix(auth, "Bearer ") {
		return "", false
	}
	token := strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
	return token, token != ""
}

func subdomainAllowed(subdomain string, allowed []string) bool {
	for _, a := range allowed {
		if a == "*" || a == subdomain {
			return true
		}
	}
	return false
}
