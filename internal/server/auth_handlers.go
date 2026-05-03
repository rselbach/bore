package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/rselbach/bore/internal/auth"
	"github.com/rselbach/bore/internal/store"
)

type createDeviceCodeResponse struct {
	DeviceCode      string `json:"device_code"`
	UserCode        string `json:"user_code"`
	VerificationURI string `json:"verification_uri"`
	ExpiresIn       int    `json:"expires_in"`
	Interval        int    `json:"interval"`
}

func (s *Server) handleCreateDeviceCode(w http.ResponseWriter, r *http.Request) {
	deviceCode, err := auth.RandomToken(32)
	if err != nil {
		s.serverError(w, "generate device code", err)
		return
	}
	userCode, err := auth.RandomUserCode()
	if err != nil {
		s.serverError(w, "generate user code", err)
		return
	}

	expiresAt := time.Now().UTC().Add(s.cfg.DeviceCodeTTL)
	interval := 5
	err = s.store.CreateDeviceCode(r.Context(), auth.HashSecret(deviceCode), auth.HashSecret(userCode), expiresAt, interval)
	if err != nil {
		s.serverError(w, "create device code", err)
		return
	}

	writeJSON(w, http.StatusCreated, createDeviceCodeResponse{
		DeviceCode:      deviceCode,
		UserCode:        userCode,
		VerificationURI: s.cfg.PublicURL("/device"),
		ExpiresIn:       int(s.cfg.DeviceCodeTTL.Seconds()),
		Interval:        interval,
	})
}

func (s *Server) handlePollDeviceCode(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DeviceCode string `json:"device_code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_json")
		return
	}

	now := time.Now().UTC()
	dc, err := s.store.DeviceCodeByDeviceHash(r.Context(), auth.HashSecret(req.DeviceCode))
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusBadRequest, "invalid_device_code")
		return
	}
	if err != nil {
		s.serverError(w, "lookup device code", err)
		return
	}
	if now.After(dc.ExpiresAt) {
		writeJSONError(w, http.StatusBadRequest, "expired_token")
		return
	}
	if dc.ConsumedAt.Valid {
		writeJSONError(w, http.StatusBadRequest, "already_consumed")
		return
	}
	if dc.LastPolledAt.Valid && now.Sub(dc.LastPolledAt.Time) < time.Duration(dc.PollInterval)*time.Second {
		writeJSONError(w, http.StatusTooManyRequests, "slow_down")
		return
	}
	_ = s.store.MarkDeviceCodePolled(r.Context(), dc.ID, now)

	if dc.Status == "pending" {
		writeJSONError(w, http.StatusAccepted, "authorization_pending")
		return
	}
	if dc.Status != "approved" || !dc.UserID.Valid {
		writeJSONError(w, http.StatusBadRequest, "access_denied")
		return
	}

	token, err := auth.RandomToken(32)
	if err != nil {
		s.serverError(w, "generate access token", err)
		return
	}
	expiresAt := now.Add(s.cfg.TokenTTL)
	err = s.store.ConsumeDeviceCode(r.Context(), dc.ID, auth.HashSecret(token), dc.UserID.Int64, expiresAt)
	if errors.Is(err, store.ErrNotFound) {
		writeJSONError(w, http.StatusBadRequest, "already_consumed")
		return
	}
	if err != nil {
		s.serverError(w, "consume device code", err)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": token,
		"token_type":   "Bearer",
		"expires_in":   int(s.cfg.TokenTTL.Seconds()),
	})
}

func (s *Server) handleDeviceSubmit(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		s.renderDeviceError(w, "Could not read the device code.")
		return
	}
	userCode := auth.NormalizeUserCode(r.FormValue("user_code"))
	dc, err := s.store.DeviceCodeByUserCodeHash(r.Context(), auth.HashSecret(userCode))
	if errors.Is(err, store.ErrNotFound) {
		s.renderDeviceError(w, "That device code was not found.")
		return
	}
	if err != nil {
		s.serverError(w, "lookup user code", err)
		return
	}
	if time.Now().UTC().After(dc.ExpiresAt) || dc.Status != "pending" {
		s.renderDeviceError(w, "That device code is expired or already used.")
		return
	}

	state, err := auth.RandomToken(32)
	if err != nil {
		s.serverError(w, "generate oauth state", err)
		return
	}
	err = s.store.CreateOAuthState(r.Context(), auth.HashSecret(state), auth.HashSecret(userCode), time.Now().UTC().Add(10*time.Minute))
	if err != nil {
		s.serverError(w, "store oauth state", err)
		return
	}

	redirect := githubAuthorizeURL(s.cfg.GitHubClientID, s.cfg.PublicURL("/auth/github/callback"), state)
	http.Redirect(w, r, redirect, http.StatusFound)
}

func (s *Server) handleGitHubStart(w http.ResponseWriter, r *http.Request) {
	userCode := auth.NormalizeUserCode(r.URL.Query().Get("user_code"))
	if userCode == "" {
		http.Redirect(w, r, "/device", http.StatusFound)
		return
	}
	r.PostForm = url.Values{"user_code": []string{userCode}}
	s.handleDeviceSubmit(w, r)
}

func (s *Server) handleGitHubCallback(w http.ResponseWriter, r *http.Request) {
	if errValue := r.URL.Query().Get("error"); errValue != "" {
		http.Error(w, errValue, http.StatusBadRequest)
		return
	}

	state := r.URL.Query().Get("state")
	code := r.URL.Query().Get("code")
	if state == "" || code == "" {
		http.Error(w, "missing oauth state or code", http.StatusBadRequest)
		return
	}

	userCodeHash, err := s.store.ConsumeOAuthState(r.Context(), auth.HashSecret(state))
	if errors.Is(err, store.ErrNotFound) {
		http.Error(w, "invalid or expired oauth state", http.StatusBadRequest)
		return
	}
	if err != nil {
		s.serverError(w, "consume oauth state", err)
		return
	}

	accessToken, err := s.exchangeGitHubCode(r.Context(), code)
	if err != nil {
		s.serverError(w, "exchange github code", err)
		return
	}
	ghUser, err := s.fetchGitHubUser(r.Context(), accessToken)
	if err != nil {
		s.serverError(w, "fetch github user", err)
		return
	}

	login := strings.ToLower(ghUser.Login)
	if _, ok := s.cfg.GitHubAllowedUsers[login]; !ok {
		http.Error(w, "github user is not allowed for this preview", http.StatusForbidden)
		return
	}

	user, err := s.store.UpsertGitHubUser(r.Context(), ghUser.ID, ghUser.Login)
	if err != nil {
		s.serverError(w, "upsert github user", err)
		return
	}
	if err := s.store.ApproveDeviceCode(r.Context(), userCodeHash, user.ID); err != nil {
		s.serverError(w, "approve device code", err)
		return
	}

	sessionValue, err := auth.RandomToken(32)
	if err != nil {
		s.serverError(w, "generate session", err)
		return
	}
	sessionExpires := time.Now().UTC().Add(s.cfg.SessionTTL)
	if err := s.store.CreateSession(r.Context(), auth.HashSecret(sessionValue), user.ID, sessionExpires); err != nil {
		s.serverError(w, "create session", err)
		return
	}
	s.setSessionCookie(w, sessionValue, sessionExpires)

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = doneTemplate.Execute(w, nil)
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request) {
	user := userFromContext(r.Context())
	writeJSON(w, http.StatusOK, map[string]any{
		"id":           user.ID,
		"github_id":    user.GitHubID,
		"github_login": user.GitHubLogin,
	})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	if header := r.Header.Get("Authorization"); strings.HasPrefix(header, "Bearer ") {
		tokenValue := strings.TrimSpace(strings.TrimPrefix(header, "Bearer "))
		if tokenValue != "" {
			_ = s.store.DeleteAccessToken(r.Context(), auth.HashSecret(tokenValue))
		}
	}
	if cookie, err := r.Cookie(s.cfg.CookieName); err == nil {
		_ = s.store.DeleteSession(r.Context(), auth.HashSecret(cookie.Value))
	}
	s.clearSessionCookie(w)
	w.WriteHeader(http.StatusNoContent)
}

func githubAuthorizeURL(clientID, redirectURI, state string) string {
	values := url.Values{}
	values.Set("client_id", clientID)
	values.Set("redirect_uri", redirectURI)
	values.Set("scope", "read:user")
	values.Set("state", state)
	return "https://github.com/login/oauth/authorize?" + values.Encode()
}

func (s *Server) exchangeGitHubCode(ctx context.Context, code string) (string, error) {
	payload := url.Values{}
	payload.Set("client_id", s.cfg.GitHubClientID)
	payload.Set("client_secret", s.cfg.GitHubClientSecret)
	payload.Set("code", code)
	payload.Set("redirect_uri", s.cfg.PublicURL("/auth/github/callback"))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://github.com/login/oauth/access_token", bytes.NewBufferString(payload.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("github token exchange failed: %s: %s", resp.Status, string(body))
	}

	var out struct {
		AccessToken string `json:"access_token"`
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", err
	}
	if out.Error != "" {
		return "", fmt.Errorf("github token exchange error: %s: %s", out.Error, out.Description)
	}
	if out.AccessToken == "" {
		return "", errors.New("github returned no access token")
	}
	return out.AccessToken, nil
}

type githubUser struct {
	ID    int64  `json:"id"`
	Login string `json:"login"`
}

func (s *Server) fetchGitHubUser(ctx context.Context, token string) (githubUser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/user", nil)
	if err != nil {
		return githubUser{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return githubUser{}, err
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 400 {
		return githubUser{}, fmt.Errorf("github user fetch failed: %s: %s", resp.Status, string(body))
	}

	var user githubUser
	if err := json.Unmarshal(body, &user); err != nil {
		return githubUser{}, err
	}
	if user.ID == 0 || user.Login == "" {
		return githubUser{}, errors.New("github user response missing id or login")
	}
	return user, nil
}

func atoiDefault(raw string, fallback int) int {
	value, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return value
}
