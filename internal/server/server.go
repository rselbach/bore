package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"time"

	"github.com/rselbach/bore/internal/auth"
	"github.com/rselbach/bore/internal/config"
	"github.com/rselbach/bore/internal/store"
	"github.com/rselbach/bore/internal/tunnel"
)

type contextKey string

const (
	contextUserKey  contextKey = "user"
	contextTokenKey contextKey = "token"
)

type Server struct {
	cfg      config.Config
	store    *store.Store
	logger   *slog.Logger
	tunnels  *tunnel.Registry
	upgrader tunnel.Upgrader
}

func New(cfg config.Config, db *store.Store, logger *slog.Logger) *Server {
	return &Server{
		cfg:      cfg,
		store:    db,
		logger:   logger,
		tunnels:  tunnel.NewRegistry(),
		upgrader: tunnel.NhooyrUpgrader{},
	}
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/", s.routeByHost)
	return s.withCleanup(mux)
}

func (s *Server) routeByHost(w http.ResponseWriter, r *http.Request) {
	host := stripPort(r.Host)
	if strings.EqualFold(host, s.cfg.BaseDomain) {
		s.handleApp(w, r)
		return
	}

	suffix := "." + s.cfg.BaseDomain
	if strings.HasSuffix(strings.ToLower(host), suffix) {
		tunnelID := strings.TrimSuffix(host, suffix)
		s.handleTunnelTraffic(tunnelID, w, r)
		return
	}

	http.NotFound(w, r)
}

func (s *Server) handleApp(w http.ResponseWriter, r *http.Request) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/":
		s.handleHome(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/healthz":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok\n"))
	case r.Method == http.MethodGet && r.URL.Path == "/device":
		s.handleDevicePage(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/device":
		s.handleDeviceSubmit(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/auth/github/start":
		s.handleGitHubStart(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/auth/github/callback":
		s.handleGitHubCallback(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/api/device-codes":
		s.handleCreateDeviceCode(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/api/device-codes/poll":
		s.handlePollDeviceCode(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/me":
		s.withUser(s.handleMe)(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/api/logout":
		s.handleLogout(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/api/tunnels/connect":
		s.withBearer(s.handleTunnelConnect)(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (s *Server) withCleanup(next http.Handler) http.Handler {
	var lastCleanup time.Time
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if time.Since(lastCleanup) > time.Minute {
			lastCleanup = time.Now()
			s.store.CleanupExpired(r.Context(), time.Now().UTC())
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) withUser(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := s.userFromRequest(w, r)
		if !ok {
			return
		}
		ctx := context.WithValue(r.Context(), contextUserKey, user)
		next(w, r.WithContext(ctx))
	}
}

func (s *Server) withBearer(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		header := r.Header.Get("Authorization")
		tokenValue, ok := strings.CutPrefix(header, "Bearer ")
		if !ok || strings.TrimSpace(tokenValue) == "" {
			writeJSONError(w, http.StatusUnauthorized, "missing_bearer_token")
			return
		}

		token, err := s.store.AccessTokenByHash(r.Context(), auth.HashSecret(strings.TrimSpace(tokenValue)))
		if errors.Is(err, store.ErrNotFound) {
			writeJSONError(w, http.StatusUnauthorized, "invalid_bearer_token")
			return
		}
		if err != nil {
			s.serverError(w, "lookup token", err)
			return
		}

		user, err := s.store.UserByID(r.Context(), token.UserID)
		if err != nil {
			s.serverError(w, "lookup user", err)
			return
		}

		ctx := context.WithValue(r.Context(), contextUserKey, user)
		ctx = context.WithValue(ctx, contextTokenKey, token)
		next(w, r.WithContext(ctx))
	}
}

func (s *Server) userFromRequest(w http.ResponseWriter, r *http.Request) (store.User, bool) {
	if header := r.Header.Get("Authorization"); strings.HasPrefix(header, "Bearer ") {
		tokenValue := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
		token, err := s.store.AccessTokenByHash(r.Context(), auth.HashSecret(tokenValue))
		if errors.Is(err, store.ErrNotFound) {
			writeJSONError(w, http.StatusUnauthorized, "invalid_bearer_token")
			return store.User{}, false
		}
		if err != nil {
			s.serverError(w, "lookup token", err)
			return store.User{}, false
		}
		user, err := s.store.UserByID(r.Context(), token.UserID)
		if err != nil {
			s.serverError(w, "lookup user", err)
			return store.User{}, false
		}
		return user, true
	}

	cookie, err := r.Cookie(s.cfg.CookieName)
	if err != nil {
		writeJSONError(w, http.StatusUnauthorized, "missing_session")
		return store.User{}, false
	}
	session, err := s.store.SessionByHash(r.Context(), auth.HashSecret(cookie.Value))
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusUnauthorized, "invalid_session")
		return store.User{}, false
	}
	if err != nil {
		s.serverError(w, "lookup session", err)
		return store.User{}, false
	}
	user, err := s.store.UserByID(r.Context(), session.UserID)
	if err != nil {
		s.serverError(w, "lookup user", err)
		return store.User{}, false
	}
	return user, true
}

func userFromContext(ctx context.Context) store.User {
	user, _ := ctx.Value(contextUserKey).(store.User)
	return user
}

func tokenFromContext(ctx context.Context) store.AccessToken {
	token, _ := ctx.Value(contextTokenKey).(store.AccessToken)
	return token
}

func (s *Server) setSessionCookie(w http.ResponseWriter, value string, expires time.Time) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cfg.CookieName,
		Value:    value,
		Path:     "/",
		Expires:  expires,
		Secure:   s.cfg.CookieSecure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     s.cfg.CookieName,
		Value:    "",
		Path:     "/",
		Expires:  time.Unix(0, 0),
		MaxAge:   -1,
		Secure:   s.cfg.CookieSecure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) serverError(w http.ResponseWriter, msg string, err error) {
	s.logger.Error(msg, "error", err)
	writeJSONError(w, http.StatusInternalServerError, "internal_error")
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, map[string]string{"error": code})
}

func stripPort(host string) string {
	if strings.Contains(host, ":") {
		if h, _, err := net.SplitHostPort(host); err == nil {
			return h
		}
	}
	return host
}
