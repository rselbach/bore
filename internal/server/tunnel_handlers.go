package server

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"

	"github.com/rselbach/bore/internal/tunnel"
)

func (s *Server) handleTunnelConnect(w http.ResponseWriter, r *http.Request) {
	user := userFromContext(r.Context())

	conn, err := s.upgrader.Accept(w, r)
	if err != nil {
		s.logger.Error("websocket upgrade failed", "error", err)
		return
	}

	tunnelID, err := tunnel.RandomID(10)
	if err != nil {
		_ = conn.Close(tunnel.CloseInternalError, "could not allocate tunnel id")
		s.logger.Error("generate tunnel id", "error", err)
		return
	}

	session := tunnel.New(tunnelID, user.ID, s.cfg.TunnelURL(tunnelID), conn, s.logger)
	if err := s.tunnels.Register(session); err != nil {
		_ = conn.Close(tunnel.CloseTryAgainLater, "tunnel id collision")
		return
	}
	defer s.tunnels.Unregister(tunnelID, session)

	if err := session.SendHello(r.Context()); err != nil {
		s.logger.Error("send tunnel hello", "error", err)
		return
	}

	s.logger.Info("tunnel connected", "tunnel_id", tunnelID, "user", user.GitHubLogin)
	session.Run(r.Context())
	s.logger.Info("tunnel disconnected", "tunnel_id", tunnelID, "user", user.GitHubLogin)
}

func (s *Server) handleTunnelTraffic(tunnelID string, w http.ResponseWriter, r *http.Request) {
	session, ok := s.tunnels.Get(tunnelID)
	if !ok {
		s.writeTunnelOffline(w)
		return
	}

	r.Header.Set("X-Forwarded-For", appendForwardedFor(r.Header.Get("X-Forwarded-For"), clientIP(r.RemoteAddr)))
	r.Header.Set("X-Forwarded-Host", r.Host)
	r.Header.Set("X-Forwarded-Proto", s.cfg.PublicScheme)

	if isWebSocketUpgrade(r) {
		s.handleTunnelWebSocket(session, w, r)
		return
	}

	resp, err := session.RoundTrip(r.Context(), r)
	if err != nil {
		s.logger.Error("tunnel roundtrip failed", "tunnel_id", tunnelID, "error", err)
		http.Error(w, "bad gateway", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	copyHeaders(w.Header(), resp.Header)
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (s *Server) handleTunnelWebSocket(session *tunnel.Session, w http.ResponseWriter, r *http.Request) {
	hijacker, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "websocket proxy unsupported", http.StatusInternalServerError)
		return
	}

	conn, rw, err := hijacker.Hijack()
	if err != nil {
		s.logger.Error("hijack websocket request", "error", err)
		return
	}
	defer conn.Close()

	stream, err := session.OpenStream(r.Context(), r)
	if err != nil {
		_, _ = rw.WriteString("HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\nContent-Length: 11\r\n\r\nbad gateway")
		_ = rw.Flush()
		return
	}
	defer stream.Close()

	resp, err := stream.WaitResponse(r.Context())
	if err != nil {
		_, _ = rw.WriteString("HTTP/1.1 502 Bad Gateway\r\nConnection: close\r\nContent-Length: 11\r\n\r\nbad gateway")
		_ = rw.Flush()
		return
	}

	if err := writeRawHTTPResponse(rw, resp); err != nil {
		return
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		return
	}

	errc := make(chan error, 2)
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := rw.Read(buf)
			if n > 0 {
				if sendErr := stream.SendRequestBody(r.Context(), buf[:n], false); sendErr != nil {
					errc <- sendErr
					return
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
					_ = stream.SendRequestBody(r.Context(), nil, true)
					errc <- nil
					return
				}
				errc <- err
				return
			}
		}
	}()

	go func() {
		for chunk := range stream.ResponseBody() {
			if len(chunk.Data) > 0 {
				if _, err := rw.Write(chunk.Data); err != nil {
					errc <- err
					return
				}
				if err := rw.Flush(); err != nil {
					errc <- err
					return
				}
			}
			if chunk.EOF {
				errc <- nil
				return
			}
		}
		errc <- nil
	}()

	<-errc
}

func (s *Server) writeTunnelOffline(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusServiceUnavailable)
	_, _ = w.Write([]byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Tunnel offline</title><style>:root{color-scheme:light dark;font-family:ui-sans-serif,system-ui,sans-serif}body{min-height:100vh;margin:0;display:grid;place-items:center;background:Canvas;color:CanvasText}main{width:min(420px,calc(100vw - 32px))}h1{font-size:32px;letter-spacing:0;margin:0 0 10px}p{line-height:1.5;color:color-mix(in srgb,CanvasText 70%,transparent)}</style></head><body><main><h1>Tunnel offline</h1><p>This bore tunnel is not connected right now.</p></main></body></html>`))
}

func isWebSocketUpgrade(r *http.Request) bool {
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket") && strings.Contains(strings.ToLower(r.Header.Get("Connection")), "upgrade")
}

func appendForwardedFor(existing, ip string) string {
	if existing == "" {
		return ip
	}
	if ip == "" {
		return existing
	}
	return existing + ", " + ip
}

func clientIP(remoteAddr string) string {
	host, _, err := net.SplitHostPort(remoteAddr)
	if err != nil {
		return remoteAddr
	}
	return host
}

func copyHeaders(dst, src http.Header) {
	for key, values := range src {
		for _, value := range values {
			dst.Add(key, value)
		}
	}
}

func writeRawHTTPResponse(rw *bufio.ReadWriter, resp *http.Response) error {
	if resp.ProtoMajor == 0 {
		resp.ProtoMajor = 1
		resp.ProtoMinor = 1
	}
	if _, err := fmt.Fprintf(rw, "HTTP/%d.%d %d %s\r\n", resp.ProtoMajor, resp.ProtoMinor, resp.StatusCode, http.StatusText(resp.StatusCode)); err != nil {
		return err
	}
	for key, values := range resp.Header {
		for _, value := range values {
			if _, err := fmt.Fprintf(rw, "%s: %s\r\n", key, value); err != nil {
				return err
			}
		}
	}
	if _, err := rw.WriteString("\r\n"); err != nil {
		return err
	}
	return rw.Flush()
}
