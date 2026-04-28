package server

import (
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/rselbach/bore/internal/auth"
	"github.com/rselbach/bore/internal/client"
	"github.com/rselbach/bore/internal/config"
	"github.com/rselbach/bore/internal/tunnel"
)

func waitForTunnel(t *testing.T, srv *Server, subdomain string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if srv.registry.Has(subdomain) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for tunnel %q to connect", subdomain)
}

func TestTunnelForwarding(t *testing.T) {
	token := "bor_dev_integrationtesttoken"
	tokenHash := auth.HashToken(token)

	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Limits.RequestTimeout = "5s"
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenHash:  tokenHash,
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}

	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Connect tunnel client.
	wsURL := "ws://" + httpSrv.Listener.Addr().String() + "/_bore/tunnel"
	wsOpts := &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": []string{"Bearer " + token},
		},
	}
	conn, _, err := websocket.Dial(ctx, wsURL, wsOpts)
	if err != nil {
		t.Fatalf("dial tunnel: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	// Send hello.
	if err := tunnel.WriteJSON(ctx, conn, tunnel.HelloMessage{
		Type:      tunnel.TypeHello,
		Subdomain: "app",
	}); err != nil {
		t.Fatalf("send hello: %v", err)
	}

	// Read welcome.
	var welcome tunnel.WelcomeMessage
	if err := tunnel.ReadJSON(ctx, conn, &welcome); err != nil {
		t.Fatalf("read welcome: %v", err)
	}
	if welcome.Type != tunnel.TypeWelcome {
		t.Fatalf("expected welcome, got %q", welcome.Type)
	}

	// Make proxy request in a goroutine.
	respCh := make(chan *http.Response, 1)
	errCh := make(chan error, 1)
	go func() {
		req, err := http.NewRequest("GET", httpSrv.URL+"/hello", nil)
		if err != nil {
			errCh <- err
			return
		}
		req.Host = "app.dev.example.com"

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			errCh <- err
			return
		}
		respCh <- resp
	}()

	// Read request_start from tunnel.
	var reqStart tunnel.RequestStartMessage
	if err := tunnel.ReadJSON(ctx, conn, &reqStart); err != nil {
		t.Fatalf("read request_start: %v", err)
	}
	if reqStart.Type != tunnel.TypeRequestStart {
		t.Fatalf("expected request_start, got %q", reqStart.Type)
	}
	if reqStart.Method != "GET" {
		t.Fatalf("method = %q, want GET", reqStart.Method)
	}
	if reqStart.Path != "/hello" {
		t.Fatalf("path = %q, want /hello", reqStart.Path)
	}
	if reqStart.RequestID == "" {
		t.Fatal("request_id is empty")
	}

	// Read request_end.
	var reqEnd tunnel.RequestEndMessage
	if err := tunnel.ReadJSON(ctx, conn, &reqEnd); err != nil {
		t.Fatalf("read request_end: %v", err)
	}
	if reqEnd.Type != tunnel.TypeRequestEnd {
		t.Fatalf("expected request_end, got %q", reqEnd.Type)
	}
	if reqEnd.RequestID != reqStart.RequestID {
		t.Fatalf("request_id mismatch: %q vs %q", reqEnd.RequestID, reqStart.RequestID)
	}

	// Send response.
	if err := tunnel.WriteJSON(ctx, conn, tunnel.ResponseStartMessage{
		Type:      tunnel.TypeResponseStart,
		RequestID: reqStart.RequestID,
		Status:    200,
		Headers: map[string][]string{
			"Content-Type": {"text/plain"},
		},
	}); err != nil {
		t.Fatalf("send response_start: %v", err)
	}

	// Send body as binary frame.
	bodyData := []byte("Hello from tunnel!")
	frame := make([]byte, tunnel.RequestIDLength+len(bodyData))
	copy(frame, reqStart.RequestID)
	copy(frame[tunnel.RequestIDLength:], bodyData)
	if err := conn.Write(ctx, websocket.MessageBinary, frame); err != nil {
		t.Fatalf("send body: %v", err)
	}

	// Send response_end.
	if err := tunnel.WriteJSON(ctx, conn, tunnel.ResponseEndMessage{
		Type:      tunnel.TypeResponseEnd,
		RequestID: reqStart.RequestID,
	}); err != nil {
		t.Fatalf("send response_end: %v", err)
	}

	// Get proxy response.
	select {
	case resp := <-respCh:
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("read body: %v", err)
		}
		if string(body) != "Hello from tunnel!" {
			t.Fatalf("body = %q, want %q", string(body), "Hello from tunnel!")
		}
	case err := <-errCh:
		t.Fatalf("proxy request: %v", err)
	case <-ctx.Done():
		t.Fatal("timeout waiting for proxy response")
	}
}

func TestInvalidTunnelResponseStatusReturnsBadGateway(t *testing.T) {
	token := "bor_dev_invalidstatustoken"
	tokenHash := auth.HashToken(token)

	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Limits.RequestTimeout = "5s"
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenHash:  tokenHash,
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}

	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsURL := "ws://" + httpSrv.Listener.Addr().String() + "/_bore/tunnel"
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": []string{"Bearer " + token},
		},
	})
	if err != nil {
		t.Fatalf("dial tunnel: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	if err := tunnel.WriteJSON(ctx, conn, tunnel.HelloMessage{
		Type:      tunnel.TypeHello,
		Subdomain: "app",
	}); err != nil {
		t.Fatalf("send hello: %v", err)
	}

	var welcome tunnel.WelcomeMessage
	if err := tunnel.ReadJSON(ctx, conn, &welcome); err != nil {
		t.Fatalf("read welcome: %v", err)
	}

	respCh := make(chan *http.Response, 1)
	errCh := make(chan error, 1)
	go func() {
		req, err := http.NewRequest("GET", httpSrv.URL+"/invalid-status", nil)
		if err != nil {
			errCh <- err
			return
		}
		req.Host = "app.dev.example.com"

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			errCh <- err
			return
		}
		respCh <- resp
	}()

	var reqStart tunnel.RequestStartMessage
	if err := tunnel.ReadJSON(ctx, conn, &reqStart); err != nil {
		t.Fatalf("read request_start: %v", err)
	}
	var reqEnd tunnel.RequestEndMessage
	if err := tunnel.ReadJSON(ctx, conn, &reqEnd); err != nil {
		t.Fatalf("read request_end: %v", err)
	}
	if reqEnd.RequestID != reqStart.RequestID {
		t.Fatalf("request_id mismatch: %q vs %q", reqEnd.RequestID, reqStart.RequestID)
	}

	if err := tunnel.WriteJSON(ctx, conn, tunnel.ResponseStartMessage{
		Type:      tunnel.TypeResponseStart,
		RequestID: reqStart.RequestID,
		Status:    0,
	}); err != nil {
		t.Fatalf("send response_start: %v", err)
	}

	select {
	case resp := <-respCh:
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusBadGateway {
			t.Fatalf("status = %d, want 502", resp.StatusCode)
		}
	case err := <-errCh:
		t.Fatalf("proxy request: %v", err)
	case <-ctx.Done():
		t.Fatal("timeout waiting for proxy response")
	}
}

func TestCancelledProxyRequestCleansPending(t *testing.T) {
	token := "bor_dev_cancelcleanup"
	tokenHash := auth.HashToken(token)

	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Limits.RequestTimeout = "5s"
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenHash:  tokenHash,
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}

	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsURL := "ws://" + httpSrv.Listener.Addr().String() + "/_bore/tunnel"
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": []string{"Bearer " + token},
		},
	})
	if err != nil {
		t.Fatalf("dial tunnel: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	if err := tunnel.WriteJSON(ctx, conn, tunnel.HelloMessage{
		Type:      tunnel.TypeHello,
		Subdomain: "app",
	}); err != nil {
		t.Fatalf("send hello: %v", err)
	}

	var welcome tunnel.WelcomeMessage
	if err := tunnel.ReadJSON(ctx, conn, &welcome); err != nil {
		t.Fatalf("read welcome: %v", err)
	}

	firstCtx, cancelFirst := context.WithCancel(context.Background())
	firstDone := make(chan error, 1)
	go func() {
		req, err := http.NewRequestWithContext(firstCtx, "GET", httpSrv.URL+"/first", nil)
		if err != nil {
			firstDone <- err
			return
		}
		req.Host = "app.dev.example.com"

		resp, err := http.DefaultClient.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		firstDone <- err
	}()

	var firstStart tunnel.RequestStartMessage
	if err := tunnel.ReadJSON(ctx, conn, &firstStart); err != nil {
		t.Fatalf("read first request_start: %v", err)
	}
	var firstEnd tunnel.RequestEndMessage
	if err := tunnel.ReadJSON(ctx, conn, &firstEnd); err != nil {
		t.Fatalf("read first request_end: %v", err)
	}

	cancelFirst()

	var abort tunnel.AbortMessage
	if err := tunnel.ReadJSON(ctx, conn, &abort); err != nil {
		t.Fatalf("read abort: %v", err)
	}
	if abort.Type != tunnel.TypeAbort || abort.RequestID != firstStart.RequestID {
		t.Fatalf("abort = %#v, want request_id %q", abort, firstStart.RequestID)
	}

	select {
	case <-firstDone:
	case <-ctx.Done():
		t.Fatal("timeout waiting for first request to finish")
	}

	if err := tunnel.WriteJSON(ctx, conn, tunnel.ResponseStartMessage{
		Type:      tunnel.TypeResponseStart,
		RequestID: firstStart.RequestID,
		Status:    http.StatusOK,
	}); err != nil {
		t.Fatalf("send late response_start: %v", err)
	}
	lateBody := []byte("late")
	frame := make([]byte, tunnel.RequestIDLength+len(lateBody))
	copy(frame, firstStart.RequestID)
	copy(frame[tunnel.RequestIDLength:], lateBody)
	if err := conn.Write(ctx, websocket.MessageBinary, frame); err != nil {
		t.Fatalf("send late body: %v", err)
	}

	secondRespCh := make(chan *http.Response, 1)
	secondErrCh := make(chan error, 1)
	go func() {
		req, err := http.NewRequest("GET", httpSrv.URL+"/second", nil)
		if err != nil {
			secondErrCh <- err
			return
		}
		req.Host = "app.dev.example.com"

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			secondErrCh <- err
			return
		}
		secondRespCh <- resp
	}()

	var secondStart tunnel.RequestStartMessage
	if err := tunnel.ReadJSON(ctx, conn, &secondStart); err != nil {
		t.Fatalf("read second request_start: %v", err)
	}
	var secondEnd tunnel.RequestEndMessage
	if err := tunnel.ReadJSON(ctx, conn, &secondEnd); err != nil {
		t.Fatalf("read second request_end: %v", err)
	}

	if err := tunnel.WriteJSON(ctx, conn, tunnel.ResponseStartMessage{
		Type:      tunnel.TypeResponseStart,
		RequestID: secondStart.RequestID,
		Status:    http.StatusNoContent,
	}); err != nil {
		t.Fatalf("send second response_start: %v", err)
	}
	if err := tunnel.WriteJSON(ctx, conn, tunnel.ResponseEndMessage{
		Type:      tunnel.TypeResponseEnd,
		RequestID: secondStart.RequestID,
	}); err != nil {
		t.Fatalf("send second response_end: %v", err)
	}

	select {
	case resp := <-secondRespCh:
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("status = %d, want 204", resp.StatusCode)
		}
	case err := <-secondErrCh:
		t.Fatalf("second proxy request: %v", err)
	case <-ctx.Done():
		t.Fatal("timeout waiting for second proxy response")
	}
}

func TestProxyTunnelOffline(t *testing.T) {
	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenHash:  "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}

	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	req, err := http.NewRequest("GET", httpSrv.URL+"/hello", nil)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	req.Host = "app.dev.example.com"

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
}

func TestProxyUnknownSubdomain(t *testing.T) {
	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenHash:  "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}

	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	req, err := http.NewRequest("GET", httpSrv.URL+"/hello", nil)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	req.Host = "other.dev.example.com"

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
}

func TestTunnelAuthRequired(t *testing.T) {
	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenHash:  "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}

	httpSrv := httptest.NewServer(srv.Handler())
	defer httpSrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	wsURL := "ws://" + httpSrv.Listener.Addr().String() + "/_bore/tunnel"
	_, resp, err := websocket.Dial(ctx, wsURL, nil)
	if err == nil {
		t.Fatal("expected dial to fail without auth")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", resp.StatusCode)
	}
}

func TestClientIPUsesForwardedForOnlyFromTrustedProxy(t *testing.T) {
	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Server.TrustedProxies = []string{"10.0.0.0/8", "127.0.0.1"}
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenEnv:   "BORE_TOKEN",
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}

	req := httptest.NewRequest("GET", "/_bore/tunnel", nil)
	req.RemoteAddr = "10.1.2.3:1234"
	req.Header.Set("X-Forwarded-For", "198.51.100.10, 10.1.2.3")
	if got := srv.clientIP(req); got != "198.51.100.10" {
		t.Fatalf("trusted proxy clientIP = %q, want 198.51.100.10", got)
	}

	req = httptest.NewRequest("GET", "/_bore/tunnel", nil)
	req.RemoteAddr = "192.0.2.1:1234"
	req.Header.Set("X-Forwarded-For", "198.51.100.10")
	if got := srv.clientIP(req); got != "192.0.2.1" {
		t.Fatalf("untrusted proxy clientIP = %q, want 192.0.2.1", got)
	}

	req = httptest.NewRequest("GET", "/_bore/tunnel", nil)
	req.RemoteAddr = "10.1.2.3:1234"
	req.Header.Set("X-Forwarded-For", "not-an-ip")
	if got := srv.clientIP(req); got != "10.1.2.3" {
		t.Fatalf("invalid forwarded clientIP = %q, want 10.1.2.3", got)
	}
}

func TestAuthLimitersExpireOldEntries(t *testing.T) {
	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenEnv:   "BORE_TOKEN",
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}

	now := time.Unix(1000, 0)
	srv.now = func() time.Time {
		return now.Add(-authLimiterTTL - time.Second)
	}
	if !srv.allowAuth("old") {
		t.Fatal("allowAuth(old) = false, want true")
	}

	srv.now = func() time.Time {
		return now
	}
	if !srv.allowAuth("fresh") {
		t.Fatal("allowAuth(fresh) = false, want true")
	}

	if _, ok := srv.authLimiters["old"]; ok {
		t.Fatal("old auth limiter was not expired")
	}
	if _, ok := srv.authLimiters["fresh"]; !ok {
		t.Fatal("fresh auth limiter was not retained")
	}
}

func TestEndToEnd(t *testing.T) {
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		w.WriteHeader(200)
		_, _ = w.Write([]byte("Hello from dev server!"))
	}))
	defer local.Close()

	token := "bor_dev_endtoendtoken"
	tokenHash := auth.HashToken(token)
	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Limits.RequestTimeout = "5s"
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenHash:  tokenHash,
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	boreSrv := httptest.NewServer(srv.Handler())
	defer boreSrv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clientDone := make(chan error, 1)
	go func() {
		cl, err := client.New(boreSrv.URL, "app", local.URL, token, log.New(io.Discard, "", 0))
		if err != nil {
			clientDone <- err
			return
		}
		clientDone <- cl.Run(ctx)
	}()

	waitForTunnel(t, srv, "app")

	req, err := http.NewRequest("GET", boreSrv.URL+"/hello", nil)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	req.Host = "app.dev.example.com"

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != 200 {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	if string(body) != "Hello from dev server!" {
		t.Fatalf("body = %q, want %q", string(body), "Hello from dev server!")
	}

	cancel()
	select {
	case <-clientDone:
	case <-time.After(2 * time.Second):
		t.Log("client goroutine did not exit cleanly")
	}
}

func TestEndToEndWithCustomControlPath(t *testing.T) {
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer local.Close()

	token := "bor_dev_customcontrolpath"
	tokenHash := auth.HashToken(token)
	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Server.ControlPath = "/custom/tunnel"
	cfg.Limits.RequestTimeout = "5s"
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenHash:  tokenHash,
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	boreSrv := httptest.NewServer(srv.Handler())
	defer boreSrv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clientDone := make(chan error, 1)
	go func() {
		cl, err := client.NewWithControlPath(boreSrv.URL, "/custom/tunnel", "app", local.URL, token, log.New(io.Discard, "", 0))
		if err != nil {
			clientDone <- err
			return
		}
		clientDone <- cl.Run(ctx)
	}()

	waitForTunnel(t, srv, "app")

	req, err := http.NewRequest("GET", boreSrv.URL+"/hello", nil)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	req.Host = "app.dev.example.com"

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", resp.StatusCode)
	}

	cancel()
	select {
	case <-clientDone:
	case <-time.After(2 * time.Second):
		t.Log("client goroutine did not exit cleanly")
	}
}

func TestQueryStringForwarding(t *testing.T) {
	queryCh := make(chan string, 1)
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		queryCh <- r.URL.RawQuery
		w.WriteHeader(http.StatusNoContent)
	}))
	defer local.Close()

	token := "bor_dev_querystring"
	tokenHash := auth.HashToken(token)
	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Limits.RequestTimeout = "5s"
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenHash:  tokenHash,
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	boreSrv := httptest.NewServer(srv.Handler())
	defer boreSrv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clientDone := make(chan error, 1)
	go func() {
		cl, err := client.New(boreSrv.URL, "app", local.URL, token, log.New(io.Discard, "", 0))
		if err != nil {
			clientDone <- err
			return
		}
		clientDone <- cl.Run(ctx)
	}()

	waitForTunnel(t, srv, "app")

	req, err := http.NewRequest("GET", boreSrv.URL+"/search?q=hello%20world&tag=a%2Fb", nil)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	req.Host = "app.dev.example.com"

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", resp.StatusCode)
	}

	select {
	case got := <-queryCh:
		want := "q=hello%20world&tag=a%2Fb"
		if got != want {
			t.Fatalf("query = %q, want %q", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for local request")
	}

	cancel()
	select {
	case <-clientDone:
	case <-time.After(2 * time.Second):
		t.Log("client goroutine did not exit cleanly")
	}
}

func TestLocalRedirectIsForwarded(t *testing.T) {
	externalCalled := make(chan struct{}, 1)
	external := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		externalCalled <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer external.Close()

	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, external.URL+"/target", http.StatusFound)
	}))
	defer local.Close()

	token := "bor_dev_redirect"
	tokenHash := auth.HashToken(token)
	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Limits.RequestTimeout = "5s"
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenHash:  tokenHash,
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	boreSrv := httptest.NewServer(srv.Handler())
	defer boreSrv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clientDone := make(chan error, 1)
	go func() {
		cl, err := client.New(boreSrv.URL, "app", local.URL, token, log.New(io.Discard, "", 0))
		if err != nil {
			clientDone <- err
			return
		}
		clientDone <- cl.Run(ctx)
	}()

	waitForTunnel(t, srv, "app")

	req, err := http.NewRequest("GET", boreSrv.URL+"/redirect", nil)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	req.Host = "app.dev.example.com"

	publicClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := publicClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusFound {
		t.Fatalf("status = %d, want 302", resp.StatusCode)
	}
	if got, want := resp.Header.Get("Location"), external.URL+"/target"; got != want {
		t.Fatalf("location = %q, want %q", got, want)
	}

	select {
	case <-externalCalled:
		t.Fatal("bore client followed local-service redirect")
	default:
	}

	cancel()
	select {
	case <-clientDone:
	case <-time.After(2 * time.Second):
		t.Log("client goroutine did not exit cleanly")
	}
}

func TestMaxConcurrentRequests(t *testing.T) {
	block := make(chan struct{})
	reqArrived := make(chan struct{}, 3)
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqArrived <- struct{}{}
		<-block
		w.WriteHeader(200)
	}))
	defer local.Close()

	token := "bor_dev_maxconcurrenttoken"
	tokenHash := auth.HashToken(token)
	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Limits.RequestTimeout = "5s"
	cfg.Limits.MaxConcurrentRequestsPerTunnel = 2
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenHash:  tokenHash,
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	boreSrv := httptest.NewServer(srv.Handler())
	defer boreSrv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clientDone := make(chan error, 1)
	go func() {
		cl, err := client.New(boreSrv.URL, "app", local.URL, token, log.New(io.Discard, "", 0))
		if err != nil {
			clientDone <- err
			return
		}
		clientDone <- cl.Run(ctx)
	}()

	waitForTunnel(t, srv, "app")

	statusCodes := make([]int, 3)
	var wg sync.WaitGroup

	// Request 0 — blocks at local server.
	wg.Add(1)
	go func() {
		defer wg.Done()
		req, _ := http.NewRequest("GET", boreSrv.URL+"/slow", nil)
		req.Host = "app.dev.example.com"
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			statusCodes[0] = -1
			return
		}
		defer resp.Body.Close()
		statusCodes[0] = resp.StatusCode
	}()
	<-reqArrived

	// Request 1 — blocks at local server.
	wg.Add(1)
	go func() {
		defer wg.Done()
		req, _ := http.NewRequest("GET", boreSrv.URL+"/slow", nil)
		req.Host = "app.dev.example.com"
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			statusCodes[1] = -1
			return
		}
		defer resp.Body.Close()
		statusCodes[1] = resp.StatusCode
	}()
	<-reqArrived

	// Request 2 — should be rejected because tunnel is at capacity.
	thirdDone := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(thirdDone)
		req, _ := http.NewRequest("GET", boreSrv.URL+"/slow", nil)
		req.Host = "app.dev.example.com"
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			statusCodes[2] = -1
			return
		}
		defer resp.Body.Close()
		statusCodes[2] = resp.StatusCode
	}()

	<-thirdDone

	// Unblock the first two.
	close(block)
	wg.Wait()

	var okCount, tooManyCount int
	for _, code := range statusCodes {
		switch code {
		case 200:
			okCount++
		case 503:
			tooManyCount++
		default:
			t.Fatalf("unexpected status code: %d", code)
		}
	}
	if okCount != 2 {
		t.Fatalf("got %d 200s, want 2", okCount)
	}
	if tooManyCount != 1 {
		t.Fatalf("got %d 503s, want 1", tooManyCount)
	}

	cancel()
	select {
	case <-clientDone:
	case <-time.After(2 * time.Second):
		t.Log("client goroutine did not exit cleanly")
	}
}

func TestMaxConcurrentRequestsCountsStreamingResponses(t *testing.T) {
	token := "bor_dev_streamconcurrency"
	tokenHash := auth.HashToken(token)
	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Limits.RequestTimeout = "5s"
	cfg.Limits.MaxConcurrentRequestsPerTunnel = 1
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenHash:  tokenHash,
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	boreSrv := httptest.NewServer(srv.Handler())
	defer boreSrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsURL := "ws://" + boreSrv.Listener.Addr().String() + "/_bore/tunnel"
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": []string{"Bearer " + token},
		},
	})
	if err != nil {
		t.Fatalf("dial tunnel: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	if err := tunnel.WriteJSON(ctx, conn, tunnel.HelloMessage{
		Type:      tunnel.TypeHello,
		Subdomain: "app",
	}); err != nil {
		t.Fatalf("send hello: %v", err)
	}

	var welcome tunnel.WelcomeMessage
	if err := tunnel.ReadJSON(ctx, conn, &welcome); err != nil {
		t.Fatalf("read welcome: %v", err)
	}

	firstRespCh := make(chan *http.Response, 1)
	firstErrCh := make(chan error, 1)
	go func() {
		req, err := http.NewRequest("GET", boreSrv.URL+"/stream", nil)
		if err != nil {
			firstErrCh <- err
			return
		}
		req.Host = "app.dev.example.com"

		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			firstErrCh <- err
			return
		}
		firstRespCh <- resp
	}()

	var firstStart tunnel.RequestStartMessage
	if err := tunnel.ReadJSON(ctx, conn, &firstStart); err != nil {
		t.Fatalf("read first request_start: %v", err)
	}
	var firstEnd tunnel.RequestEndMessage
	if err := tunnel.ReadJSON(ctx, conn, &firstEnd); err != nil {
		t.Fatalf("read first request_end: %v", err)
	}
	if firstEnd.RequestID != firstStart.RequestID {
		t.Fatalf("first request_id mismatch: %q vs %q", firstEnd.RequestID, firstStart.RequestID)
	}

	if err := tunnel.WriteJSON(ctx, conn, tunnel.ResponseStartMessage{
		Type:      tunnel.TypeResponseStart,
		RequestID: firstStart.RequestID,
		Status:    http.StatusOK,
	}); err != nil {
		t.Fatalf("send first response_start: %v", err)
	}

	req, err := http.NewRequest("GET", boreSrv.URL+"/fast", nil)
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	req.Host = "app.dev.example.com"

	resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("do second request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}

	if err := tunnel.WriteJSON(ctx, conn, tunnel.ResponseEndMessage{
		Type:      tunnel.TypeResponseEnd,
		RequestID: firstStart.RequestID,
	}); err != nil {
		t.Fatalf("send first response_end: %v", err)
	}

	select {
	case firstResp := <-firstRespCh:
		defer firstResp.Body.Close()
		if firstResp.StatusCode != http.StatusOK {
			t.Fatalf("first status = %d, want 200", firstResp.StatusCode)
		}
	case err := <-firstErrCh:
		t.Fatalf("first proxy request: %v", err)
	case <-ctx.Done():
		t.Fatal("timeout waiting for first proxy response")
	}
}

func TestRequestTimeoutAbortsStalledResponseBody(t *testing.T) {
	token := "bor_dev_bodytimeout"
	tokenHash := auth.HashToken(token)
	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Limits.RequestTimeout = "100ms"
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenHash:  tokenHash,
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	boreSrv := httptest.NewServer(srv.Handler())
	defer boreSrv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsURL := "ws://" + boreSrv.Listener.Addr().String() + "/_bore/tunnel"
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": []string{"Bearer " + token},
		},
	})
	if err != nil {
		t.Fatalf("dial tunnel: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "")

	if err := tunnel.WriteJSON(ctx, conn, tunnel.HelloMessage{
		Type:      tunnel.TypeHello,
		Subdomain: "app",
	}); err != nil {
		t.Fatalf("send hello: %v", err)
	}

	var welcome tunnel.WelcomeMessage
	if err := tunnel.ReadJSON(ctx, conn, &welcome); err != nil {
		t.Fatalf("read welcome: %v", err)
	}

	requestDone := make(chan error, 1)
	go func() {
		req, err := http.NewRequest("GET", boreSrv.URL+"/stall", nil)
		if err != nil {
			requestDone <- err
			return
		}
		req.Host = "app.dev.example.com"

		resp, err := http.DefaultClient.Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		requestDone <- err
	}()

	var reqStart tunnel.RequestStartMessage
	if err := tunnel.ReadJSON(ctx, conn, &reqStart); err != nil {
		t.Fatalf("read request_start: %v", err)
	}
	var reqEnd tunnel.RequestEndMessage
	if err := tunnel.ReadJSON(ctx, conn, &reqEnd); err != nil {
		t.Fatalf("read request_end: %v", err)
	}
	if reqEnd.RequestID != reqStart.RequestID {
		t.Fatalf("request_id mismatch: %q vs %q", reqEnd.RequestID, reqStart.RequestID)
	}

	if err := tunnel.WriteJSON(ctx, conn, tunnel.ResponseStartMessage{
		Type:      tunnel.TypeResponseStart,
		RequestID: reqStart.RequestID,
		Status:    http.StatusOK,
	}); err != nil {
		t.Fatalf("send response_start: %v", err)
	}

	var abort tunnel.AbortMessage
	if err := tunnel.ReadJSON(ctx, conn, &abort); err != nil {
		t.Fatalf("read abort: %v", err)
	}
	if abort.Type != tunnel.TypeAbort || abort.RequestID != reqStart.RequestID {
		t.Fatalf("abort = %#v, want request_id %q", abort, reqStart.RequestID)
	}

	select {
	case err := <-requestDone:
		if err != nil {
			t.Fatalf("proxy request returned error: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("timeout waiting for proxy request to finish")
	}
}

func TestPostBodyForwarding(t *testing.T) {
	var echoBody []byte
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		echoBody = body
		w.Header().Set("Content-Type", r.Header.Get("Content-Type"))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(body)
	}))
	defer local.Close()

	token := "bor_dev_posttesttoken"
	tokenHash := auth.HashToken(token)
	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Limits.RequestTimeout = "5s"
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenHash:  tokenHash,
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	boreSrv := httptest.NewServer(srv.Handler())
	defer boreSrv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clientDone := make(chan error, 1)
	go func() {
		cl, err := client.New(boreSrv.URL, "app", local.URL, token, log.New(io.Discard, "", 0))
		if err != nil {
			clientDone <- err
			return
		}
		clientDone <- cl.Run(ctx)
	}()

	waitForTunnel(t, srv, "app")

	sendBody := `{"user":"Troy Barnes","school":"Greendale Community College","mascot":"Human Being"}`
	req, err := http.NewRequest("POST", boreSrv.URL+"/echo", strings.NewReader(sendBody))
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	req.Host = "app.dev.example.com"
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}

	if string(body) != sendBody {
		t.Fatalf("body = %q, want %q", string(body), sendBody)
	}

	if string(echoBody) != sendBody {
		t.Fatalf("echo body = %q, want %q", string(echoBody), sendBody)
	}

	cancel()
	select {
	case <-clientDone:
	case <-time.After(2 * time.Second):
		t.Log("client goroutine did not exit cleanly")
	}
}

func TestMaxRequestBodyRejectsContentLength(t *testing.T) {
	localCalled := make(chan struct{}, 1)
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		localCalled <- struct{}{}
		w.WriteHeader(http.StatusOK)
	}))
	defer local.Close()

	token := "bor_dev_maxbodycontentlength"
	tokenHash := auth.HashToken(token)
	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Limits.MaxRequestBody = "8b"
	cfg.Limits.RequestTimeout = "5s"
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenHash:  tokenHash,
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	boreSrv := httptest.NewServer(srv.Handler())
	defer boreSrv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clientDone := make(chan error, 1)
	go func() {
		cl, err := client.New(boreSrv.URL, "app", local.URL, token, log.New(io.Discard, "", 0))
		if err != nil {
			clientDone <- err
			return
		}
		clientDone <- cl.Run(ctx)
	}()

	waitForTunnel(t, srv, "app")

	req, err := http.NewRequest("POST", boreSrv.URL+"/upload", strings.NewReader("0123456789"))
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	req.Host = "app.dev.example.com"

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", resp.StatusCode)
	}

	select {
	case <-localCalled:
		t.Fatal("local service received oversized known-length request")
	default:
	}

	cancel()
	select {
	case <-clientDone:
	case <-time.After(2 * time.Second):
		t.Log("client goroutine did not exit cleanly")
	}
}

func TestMaxRequestBodyRejectsStreamingBody(t *testing.T) {
	local := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(http.StatusOK)
	}))
	defer local.Close()

	token := "bor_dev_maxbodystreaming"
	tokenHash := auth.HashToken(token)
	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Limits.MaxRequestBody = "8b"
	cfg.Limits.RequestTimeout = "5s"
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenHash:  tokenHash,
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	boreSrv := httptest.NewServer(srv.Handler())
	defer boreSrv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	clientDone := make(chan error, 1)
	go func() {
		cl, err := client.New(boreSrv.URL, "app", local.URL, token, log.New(io.Discard, "", 0))
		if err != nil {
			clientDone <- err
			return
		}
		clientDone <- cl.Run(ctx)
	}()

	waitForTunnel(t, srv, "app")

	req, err := http.NewRequest("POST", boreSrv.URL+"/upload", io.NopCloser(strings.NewReader("0123456789")))
	if err != nil {
		t.Fatalf("create request: %v", err)
	}
	req.Host = "app.dev.example.com"
	req.ContentLength = -1

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("do request: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", resp.StatusCode)
	}

	cancel()
	select {
	case <-clientDone:
	case <-time.After(2 * time.Second):
		t.Log("client goroutine did not exit cleanly")
	}
}

func TestCheckEndpoint(t *testing.T) {
	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Server.TLSCheckPath = "/_bore/tls_check"
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenHash:  "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	boreSrv := httptest.NewServer(srv.Handler())
	defer boreSrv.Close()

	tests := []struct {
		name   string
		domain string
		want   int
	}{
		{name: "valid subdomain", domain: "app.dev.example.com", want: http.StatusOK},
		{name: "valid subdomain with port", domain: "app.dev.example.com:443", want: http.StatusOK},
		{name: "unconfigured subdomain", domain: "other.dev.example.com", want: http.StatusNotFound},
		{name: "empty domain", domain: "", want: http.StatusBadRequest},
		{name: "base domain", domain: "dev.example.com", want: http.StatusNotFound},
		{name: "different domain", domain: "other.com", want: http.StatusNotFound},
		{name: "nested subdomain", domain: "one.two.dev.example.com", want: http.StatusNotFound},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			u := boreSrv.URL + "/_bore/tls_check?domain=" + tc.domain
			resp, err := http.Get(u)
			if err != nil {
				t.Fatalf("http.Get: %v", err)
			}
			defer resp.Body.Close()

			if resp.StatusCode != tc.want {
				t.Fatalf("status = %d, want %d", resp.StatusCode, tc.want)
			}
		})
	}
}

func TestCheckEndpointDisabledByDefault(t *testing.T) {
	cfg := config.Default()
	cfg.Server.BaseDomain = "dev.example.com"
	cfg.Clients = []config.ClientConfig{
		{
			Name:       "test",
			TokenHash:  "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
			Subdomains: []string{"app"},
		},
	}

	srv, err := New(&cfg, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("create server: %v", err)
	}
	boreSrv := httptest.NewServer(srv.Handler())
	defer boreSrv.Close()

	resp, err := http.Get(boreSrv.URL + "/_bore/tls_check?domain=app.dev.example.com")
	if err != nil {
		t.Fatalf("http.Get: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
}
