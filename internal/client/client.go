package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/rselbach/bore/internal/config"
	"github.com/rselbach/bore/internal/httpheaders"
	"github.com/rselbach/bore/internal/tunnel"
)

// Client connects to a Bore server and forwards tunneled HTTP requests
// to a local service.
type Client struct {
	serverURL   string
	controlPath string
	subdomain   string
	localBase   *url.URL
	token       string
	logger      *log.Logger

	httpClient *http.Client
	conn       *websocket.Conn
	writeMu    sync.Mutex
	mu         sync.Mutex
	pending    map[string]*requestState
}

type requestState struct {
	ctx    context.Context
	cancel context.CancelFunc
	bodyW  *io.PipeWriter
	chunks chan []byte
	mu     sync.Mutex
	closed bool
	err    error
}

// New creates a tunnel client.
func New(serverURL, subdomain, localURL, token string, logger *log.Logger) (*Client, error) {
	return NewWithControlPath(serverURL, "/_bore/tunnel", subdomain, localURL, token, logger)
}

// NewWithControlPath creates a tunnel client using a custom server control path.
func NewWithControlPath(serverURL, controlPath, subdomain, localURL, token string, logger *log.Logger) (*Client, error) {
	return NewWithControlPathAllowInsecure(serverURL, controlPath, subdomain, localURL, token, false, logger)
}

// NewWithControlPathAllowInsecure creates a tunnel client using a custom server
// control path and optionally allows bearer tokens over non-localhost HTTP.
func NewWithControlPathAllowInsecure(serverURL, controlPath, subdomain, localURL, token string, allowInsecure bool, logger *log.Logger) (*Client, error) {
	if err := validateServerURL(serverURL, allowInsecure); err != nil {
		return nil, err
	}
	if !config.ValidControlPath(controlPath) {
		return nil, fmt.Errorf("control path must start with / and must not be /")
	}

	local, err := parseLocalURL(localURL)
	if err != nil {
		return nil, err
	}
	return &Client{
		serverURL:   serverURL,
		controlPath: controlPath,
		subdomain:   subdomain,
		localBase:   local,
		token:       token,
		logger:      logger,
		httpClient:  newLocalHTTPClient(),
		pending:     make(map[string]*requestState),
	}, nil
}

var errEvicted = errors.New("evicted by newer client")

// Run connects to the Bore server with exponential backoff reconnection
// and blocks until ctx is cancelled.
func (c *Client) Run(ctx context.Context) error {
	var backoff time.Duration
	for {
		connCtx, connCancel := context.WithCancel(ctx)
		err := c.runOnce(connCtx)
		connCancel()
		time.Sleep(100 * time.Millisecond) // drain in-flight request goroutines

		if err == nil || errors.Is(err, errEvicted) || ctx.Err() != nil {
			return nil
		}

		c.logger.Printf("disconnected: %v", err)
		backoff = c.nextBackoff(backoff)
		c.logger.Printf("reconnecting in %v...", backoff)
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// runOnce connects to the server and runs the read loop for a single
// tunnel session. It returns when the connection ends or ctx is cancelled.
func (c *Client) runOnce(ctx context.Context) error {
	wsURL, err := c.webSocketURL()
	if err != nil {
		return err
	}

	c.conn, _, err = websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{
			"Authorization": []string{"Bearer " + c.token},
		},
	})
	if err != nil {
		return fmt.Errorf("dial tunnel: %w", err)
	}
	c.conn.SetReadLimit(1 << 20)
	defer c.conn.Close(websocket.StatusNormalClosure, "")

	if err := tunnel.WriteJSON(ctx, c.conn, tunnel.HelloMessage{
		Type:      tunnel.TypeHello,
		Subdomain: c.subdomain,
	}); err != nil {
		return fmt.Errorf("send hello: %w", err)
	}

	var welcome tunnel.WelcomeMessage
	if err := tunnel.ReadJSON(ctx, c.conn, &welcome); err != nil {
		return fmt.Errorf("read welcome: %w", err)
	}
	if welcome.Version != tunnel.ProtocolVersion {
		return fmt.Errorf("protocol version mismatch: server=%d, client=%d", welcome.Version, tunnel.ProtocolVersion)
	}
	c.logger.Printf("connected: %s", welcome.Message)

	for {
		typ, data, err := c.conn.Read(ctx)
		if err != nil {
			if websocket.CloseStatus(err) == websocket.StatusGoingAway {
				c.logger.Printf("evicted by newer client")
				return errEvicted
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return fmt.Errorf("read message: %w", err)
		}

		switch typ {
		case websocket.MessageText:
			if err := c.handleText(ctx, data); err != nil {
				c.logger.Printf("handle text: %v", err)
			}
		case websocket.MessageBinary:
			if err := c.handleBinary(data); err != nil {
				c.logger.Printf("handle binary: %v", err)
			}
		}
	}
}

func (c *Client) nextBackoff(prev time.Duration) time.Duration {
	const (
		initial = 500 * time.Millisecond
		max     = 30 * time.Second
	)
	if prev == 0 {
		return initial
	}
	next := prev * 2
	if next > max {
		return max
	}
	return next
}

func (c *Client) handleText(ctx context.Context, data []byte) error {
	var base struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &base); err != nil {
		return err
	}

	switch base.Type {
	case tunnel.TypeRequestStart:
		var msg tunnel.RequestStartMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			return err
		}
		reqCtx, cancel := context.WithCancel(ctx)
		bodyR, bodyW := io.Pipe()
		rs := &requestState{
			ctx:    reqCtx,
			cancel: cancel,
			bodyW:  bodyW,
			chunks: make(chan []byte, tunnel.StreamChunkQueueDepth),
		}
		c.mu.Lock()
		c.pending[msg.RequestID] = rs
		c.mu.Unlock()
		go rs.writeBodyChunks()
		go c.handleRequest(reqCtx, &msg, bodyR, rs)

	case tunnel.TypeRequestEnd:
		var msg tunnel.RequestEndMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			return err
		}
		c.handleRequestEnd(&msg)

	case tunnel.TypeAbort:
		var msg tunnel.AbortMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			return err
		}
		c.handleAbort(&msg)

	case tunnel.TypePing:
		_ = c.writeJSON(ctx, tunnel.PongMessage{Type: tunnel.TypePong})

	default:
		// Ignore unknown message types for forward compatibility.
	}
	return nil
}

func (c *Client) handleBinary(data []byte) error {
	if len(data) < tunnel.RequestIDLength {
		return fmt.Errorf("binary frame too short: %d bytes", len(data))
	}
	chunk := data[tunnel.RequestIDLength:]

	c.mu.Lock()
	rs, ok := c.pending[string(data[:tunnel.RequestIDLength])]
	c.mu.Unlock()
	if !ok {
		return nil
	}

	if len(chunk) == 0 {
		return nil
	}

	chunkCopy := append([]byte(nil), chunk...)
	if rs.enqueueChunk(chunkCopy) {
		return nil
	}

	rs.cancel()
	return fmt.Errorf("request body stream is not being consumed")
}

func (rs *requestState) enqueueChunk(chunk []byte) bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.chunks == nil || rs.closed {
		return true
	}
	select {
	case rs.chunks <- chunk:
		return true
	default:
		rs.closed = true
		rs.err = errors.New("request body stream is not being consumed")
		close(rs.chunks)
		return false
	}
}

func (rs *requestState) closeBody(err error) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.closed {
		return
	}
	rs.closed = true
	rs.err = err
	if rs.chunks != nil {
		close(rs.chunks)
		return
	}
	if err != nil {
		_ = rs.bodyW.CloseWithError(err)
		return
	}
	_ = rs.bodyW.Close()
}

func (rs *requestState) writeBodyChunks() {
	for chunk := range rs.chunks {
		if _, err := rs.bodyW.Write(chunk); err != nil {
			rs.mu.Lock()
			rs.closed = true
			rs.err = err
			rs.mu.Unlock()
			return
		}
	}

	rs.mu.Lock()
	err := rs.err
	rs.mu.Unlock()
	if err != nil {
		_ = rs.bodyW.CloseWithError(err)
		return
	}
	_ = rs.bodyW.Close()
}

func (c *Client) handleRequestEnd(msg *tunnel.RequestEndMessage) {
	c.mu.Lock()
	rs, ok := c.pending[msg.RequestID]
	c.mu.Unlock()
	if !ok {
		return
	}

	rs.closeBody(nil)
}

func (c *Client) handleAbort(msg *tunnel.AbortMessage) {
	c.mu.Lock()
	rs, ok := c.pending[msg.RequestID]
	c.mu.Unlock()
	if !ok {
		return
	}
	rs.closeBody(errors.New("server aborted request"))
	rs.cancel()
}

func (c *Client) handleRequest(ctx context.Context, msg *tunnel.RequestStartMessage, bodyR io.Reader, rs *requestState) {
	defer func() {
		c.mu.Lock()
		delete(c.pending, msg.RequestID)
		c.mu.Unlock()
		rs.closeBody(nil)
	}()

	localURL, err := c.localURLForRequest(msg.Path)
	if err != nil {
		c.logger.Printf("invalid tunneled request path %q: %v", msg.Path, err)
		c.sendErrorResponse(ctx, msg.RequestID, http.StatusBadGateway)
		return
	}

	req, err := http.NewRequestWithContext(ctx, msg.Method, localURL.String(), bodyR)
	if err != nil {
		c.sendErrorResponse(ctx, msg.RequestID, http.StatusBadGateway)
		return
	}

	for k, vv := range msg.Headers {
		for _, v := range vv {
			req.Header.Add(k, v)
		}
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		c.logger.Printf("local request failed: %v", err)
		c.sendErrorResponse(ctx, msg.RequestID, http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	if err := c.writeJSON(ctx, tunnel.ResponseStartMessage{
		Type:      tunnel.TypeResponseStart,
		RequestID: msg.RequestID,
		Status:    resp.StatusCode,
		Headers:   httpheaders.CloneForwarded(resp.Header),
	}); err != nil {
		c.logger.Printf("send response_start: %v", err)
		return
	}

	buf := make([]byte, 32*1024)
	for {
		n, err := resp.Body.Read(buf)
		if n > 0 {
			frame := make([]byte, tunnel.RequestIDLength+n)
			copy(frame, msg.RequestID)
			copy(frame[tunnel.RequestIDLength:], buf[:n])
			if err := c.writeFrame(ctx, frame); err != nil {
				c.logger.Printf("send body: %v", err)
				return
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			c.logger.Printf("read local body: %v", err)
			return
		}
	}

	if err := c.writeJSON(ctx, tunnel.ResponseEndMessage{
		Type:      tunnel.TypeResponseEnd,
		RequestID: msg.RequestID,
	}); err != nil {
		c.logger.Printf("send response_end: %v", err)
	}
}

func newLocalHTTPClient() *http.Client {
	var transport *http.Transport
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = t.Clone()
	} else {
		transport = &http.Transport{}
	}
	transport.Proxy = nil

	return &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func validateServerURL(raw string, allowInsecure bool) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("parse server URL: %w", err)
	}
	if u.Host == "" {
		return fmt.Errorf("server URL must include a host")
	}
	switch u.Scheme {
	case "https":
		return nil
	case "http":
		if allowInsecure || isLoopbackHost(u.Hostname()) {
			return nil
		}
		return fmt.Errorf("plain HTTP server URLs require localhost or -insecure")
	default:
		return fmt.Errorf("unsupported server scheme %q", u.Scheme)
	}
}

func isLoopbackHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if host == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(host)
	return err == nil && addr.IsLoopback()
}

func parseLocalURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("parse local URL: %w", err)
	}
	if u.Host == "" {
		return nil, fmt.Errorf("local URL must include a host")
	}
	switch u.Scheme {
	case "http", "https":
		return u, nil
	default:
		return nil, fmt.Errorf("unsupported local scheme %q", u.Scheme)
	}
}

func (c *Client) localURLForRequest(requestURI string) (*url.URL, error) {
	u, err := url.ParseRequestURI(requestURI)
	if err != nil {
		return nil, err
	}
	if u.IsAbs() || u.Host != "" {
		return nil, fmt.Errorf("absolute request URI is not supported")
	}

	return c.localBase.ResolveReference(&url.URL{
		Path:       u.Path,
		RawPath:    u.RawPath,
		RawQuery:   u.RawQuery,
		ForceQuery: u.ForceQuery,
	}), nil
}

func (c *Client) sendErrorResponse(ctx context.Context, requestID string, status int) {
	_ = c.writeJSON(ctx, tunnel.ResponseStartMessage{
		Type:      tunnel.TypeResponseStart,
		RequestID: requestID,
		Status:    status,
	})
	_ = c.writeJSON(ctx, tunnel.ResponseEndMessage{
		Type:      tunnel.TypeResponseEnd,
		RequestID: requestID,
	})
}

func (c *Client) writeJSON(ctx context.Context, v interface{}) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.conn.Write(ctx, websocket.MessageText, data)
}

func (c *Client) writeFrame(ctx context.Context, frame []byte) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return c.conn.Write(ctx, websocket.MessageBinary, frame)
}

func (c *Client) webSocketURL() (string, error) {
	u, err := url.Parse(c.serverURL)
	if err != nil {
		return "", fmt.Errorf("parse server URL: %w", err)
	}

	switch u.Scheme {
	case "https":
		u.Scheme = "wss"
	case "http":
		u.Scheme = "ws"
	default:
		return "", fmt.Errorf("unsupported server scheme %q", u.Scheme)
	}

	u.Path = c.controlPath
	u.RawQuery = ""
	return u.String(), nil
}
