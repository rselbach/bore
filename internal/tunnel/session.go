package tunnel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/rselbach/bore/internal/httpheaders"
)

var (
	// ErrTooManyConcurrent is returned by Forward when the tunnel has
	// reached its configured maximum number of in-flight requests.
	ErrTooManyConcurrent = errors.New("too many concurrent requests")

	// ErrRequestBodyTooLarge is returned by Forward when the incoming
	// request body exceeds the configured size limit.
	ErrRequestBodyTooLarge = errors.New("request body too large")
)

const abortWriteTimeout = 5 * time.Second

// ProxyResponse is the response received from a tunnel client for a
// proxied request.
type ProxyResponse struct {
	Status int
	Header http.Header
	Body   io.ReadCloser
}

// Session manages a single WebSocket tunnel connection from a client.
// It multiplexes proxied HTTP requests over the WebSocket by
// assigning each request a unique request_id.
type Session struct {
	conn          *websocket.Conn
	ctx           context.Context
	cancel        context.CancelFunc
	logger        *log.Logger
	idleTimeout   time.Duration
	maxConcurrent int

	writeMu      sync.Mutex // serializes WebSocket writes
	mu           sync.Mutex
	pending      map[string]*pendingRequest // requestID → pending
	lastActivity atomic.Int64
	activeReqs   atomic.Int32
	evicted      atomic.Bool
}

type pendingRequest struct {
	responseCh chan *ProxyResponse
	errorCh    chan error
	release    func()
	bodyW      *io.PipeWriter
	chunks     chan []byte
	mu         sync.Mutex
	done       bool
	started    bool
	closeErr   error
}

// NewSession creates a tunnel session over conn.
func NewSession(conn *websocket.Conn, logger *log.Logger, idleTimeout time.Duration, maxConcurrent int) *Session {
	ctx, cancel := context.WithCancel(context.Background())
	return &Session{
		conn:          conn,
		ctx:           ctx,
		cancel:        cancel,
		logger:        logger,
		idleTimeout:   idleTimeout,
		maxConcurrent: maxConcurrent,
		pending:       make(map[string]*pendingRequest),
	}
}

// Close terminates the session and all pending requests.
func (s *Session) Close() {
	s.cancel()
}

// CloseEvicted closes the session because a newer client claimed the
// subdomain. The WebSocket is closed with StatusGoingAway so the
// client knows not to reconnect.
func (s *Session) CloseEvicted() {
	s.evicted.Store(true)
	s.Close()
}

// Subprotocol runs the session read loop until the WebSocket closes
// or the session context is cancelled. It must be called exactly once
// per session after the hello handshake completes.
func (s *Session) Subprotocol() error {
	defer s.cancel()
	defer func() {
		code := websocket.StatusNormalClosure
		reason := ""
		if s.evicted.Load() {
			code = websocket.StatusGoingAway
			reason = "replaced by newer client"
		}
		s.conn.Close(code, reason)
	}()
	defer s.cleanupPending()

	s.lastActivity.Store(time.Now().UnixNano())

	if s.idleTimeout > 0 {
		go s.pingLoop()
		go s.idleCheckLoop()
	}

	for {
		typ, data, err := s.conn.Read(s.ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return nil
			}
			return fmt.Errorf("read tunnel message: %w", err)
		}
		s.lastActivity.Store(time.Now().UnixNano())

		switch typ {
		case websocket.MessageText:
			if err := s.handleText(data); err != nil {
				s.logger.Printf("tunnel message error: %v", err)
			}
		case websocket.MessageBinary:
			if err := s.handleBinary(data); err != nil {
				s.logger.Printf("tunnel binary error: %v", err)
			}
		}
	}
}

// Forward submits an HTTP request to the tunnel client and waits for
// the proxied response. maxBody limits the request body size read from
// the caller; set to 0 to use no limit.
func (s *Session) Forward(ctx context.Context, r *http.Request, maxBody int64) (*ProxyResponse, error) {
	if maxBody > 0 && r.ContentLength > maxBody {
		return nil, ErrRequestBodyTooLarge
	}

	current := s.activeReqs.Add(1)
	if int(current) > s.maxConcurrent {
		s.activeReqs.Add(-1)
		return nil, ErrTooManyConcurrent
	}

	var releaseOnce sync.Once
	releaseActive := func() {
		releaseOnce.Do(func() {
			s.activeReqs.Add(-1)
		})
	}
	releaseOnReturn := true
	defer func() {
		if releaseOnReturn {
			releaseActive()
		}
	}()

	requestID := uuid.New().String()

	pr := &pendingRequest{
		responseCh: make(chan *ProxyResponse, 1),
		errorCh:    make(chan error, 1),
		release:    releaseActive,
	}

	s.mu.Lock()
	s.pending[requestID] = pr
	s.mu.Unlock()

	// Build and send request_start.
	reqStart := RequestStartMessage{
		Type:      TypeRequestStart,
		RequestID: requestID,
		Method:    r.Method,
		Path:      r.URL.RequestURI(),
		Headers:   httpheaders.CloneForwarded(r.Header),
	}
	if err := s.writeJSON(ctx, reqStart); err != nil {
		s.removePending(requestID, err)
		return nil, fmt.Errorf("send request_start: %w", err)
	}

	if err := s.streamRequestBody(ctx, requestID, r.Body, maxBody); err != nil {
		s.removePending(requestID, err)
		s.sendAbort(requestID)
		return nil, err
	}

	// Send request_end.
	reqEnd := RequestEndMessage{
		Type:      TypeRequestEnd,
		RequestID: requestID,
	}
	if err := s.writeJSON(ctx, reqEnd); err != nil {
		s.removePending(requestID, err)
		s.sendAbort(requestID)
		return nil, fmt.Errorf("send request_end: %w", err)
	}

	// Wait for response or cancellation.
	select {
	case resp := <-pr.responseCh:
		releaseOnReturn = false
		return resp, nil
	case err := <-pr.errorCh:
		return nil, err
	case <-ctx.Done():
		// Caller cancelled; tell the client to abort.
		s.removePending(requestID, ctx.Err())
		s.sendAbort(requestID)
		return nil, ctx.Err()
	case <-s.ctx.Done():
		s.removePending(requestID, errors.New("tunnel disconnected"))
		return nil, errors.New("tunnel disconnected")
	}
}

func (s *Session) streamRequestBody(ctx context.Context, requestID string, body io.Reader, maxBody int64) error {
	buf := make([]byte, 32*1024)
	var forwarded int64

	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := readWithContext(ctx, body, buf)
		if n > 0 {
			chunk := buf[:n]
			if maxBody > 0 {
				remaining := maxBody - forwarded
				if remaining <= 0 {
					return ErrRequestBodyTooLarge
				}
				if int64(len(chunk)) > remaining {
					if remaining > 0 {
						if werr := s.writeBodyChunk(ctx, requestID, chunk[:remaining]); werr != nil {
							return fmt.Errorf("send body chunk: %w", werr)
						}
					}
					return ErrRequestBodyTooLarge
				}
			}

			if werr := s.writeBodyChunk(ctx, requestID, chunk); werr != nil {
				return fmt.Errorf("send body chunk: %w", werr)
			}
			forwarded += int64(len(chunk))
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ctxErr
			}
			return fmt.Errorf("read request body: %w", err)
		}
	}
}

type readResult struct {
	n   int
	err error
}

func readWithContext(ctx context.Context, body io.Reader, buf []byte) (int, error) {
	resultCh := make(chan readResult, 1)
	go func() {
		n, err := body.Read(buf)
		resultCh <- readResult{n: n, err: err}
	}()

	select {
	case result := <-resultCh:
		return result.n, result.err
	case <-ctx.Done():
		if closer, ok := body.(io.Closer); ok {
			_ = closer.Close()
		}
		return 0, ctx.Err()
	}
}

func (s *Session) handleText(data []byte) error {
	var base struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &base); err != nil {
		return fmt.Errorf("unmarshal message type: %w", err)
	}

	switch base.Type {
	case TypeResponseStart:
		var msg ResponseStartMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			return fmt.Errorf("unmarshal response_start: %w", err)
		}
		if err := ValidateResponseStart(&msg); err != nil {
			if ValidRequestID(msg.RequestID) {
				if s.removePending(msg.RequestID, err) {
					s.sendAbort(msg.RequestID)
				}
			}
			return err
		}
		s.handleResponseStart(&msg)

	case TypeResponseEnd:
		var msg ResponseEndMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			return fmt.Errorf("unmarshal response_end: %w", err)
		}
		if err := ValidateResponseEnd(&msg); err != nil {
			return err
		}
		s.handleResponseEnd(&msg)

	case TypeAbort:
		var msg AbortMessage
		if err := json.Unmarshal(data, &msg); err != nil {
			return fmt.Errorf("unmarshal abort: %w", err)
		}
		if err := ValidateAbort(&msg); err != nil {
			return err
		}
		s.handleAbort(&msg)

	case TypePing:
		_ = s.writeJSON(s.ctx, PongMessage{Type: TypePong})

	case TypePong:
		// No-op for now; could be used for latency tracking.

	default:
		// Unknown message type — ignore for forward compatibility.
	}

	return nil
}

func (s *Session) handleResponseStart(msg *ResponseStartMessage) {
	s.mu.Lock()
	pr, ok := s.pending[msg.RequestID]
	s.mu.Unlock()
	if !ok {
		return
	}

	pr.mu.Lock()
	if pr.done {
		pr.mu.Unlock()
		return
	}
	if pr.started {
		pr.mu.Unlock()
		if s.removePending(msg.RequestID, errors.New("duplicate response_start")) {
			s.sendAbort(msg.RequestID)
		}
		return
	}
	bodyR, bodyW := io.Pipe()
	pr.bodyW = bodyW
	pr.chunks = make(chan []byte, StreamChunkQueueDepth)
	pr.started = true
	pr.mu.Unlock()
	go pr.writeBodyChunks()

	resp := &ProxyResponse{
		Status: msg.Status,
		Header: toHTTPHeader(msg.Headers),
		Body: &responseBody{
			reader:  bodyR,
			release: pr.release,
			onClose: func() {
				if s.removePending(msg.RequestID, errors.New("proxy response body closed")) {
					s.sendAbort(msg.RequestID)
				}
			},
		},
	}

	select {
	case pr.responseCh <- resp:
	case <-s.ctx.Done():
	}
}

func (s *Session) handleResponseEnd(msg *ResponseEndMessage) {
	s.mu.Lock()
	pr, ok := s.pending[msg.RequestID]
	s.mu.Unlock()
	if !ok {
		return
	}

	pr.mu.Lock()
	started := pr.started
	pr.mu.Unlock()
	if !started {
		if s.removePending(msg.RequestID, errors.New("response_end before response_start")) {
			s.sendAbort(msg.RequestID)
		}
		return
	}

	s.removePending(msg.RequestID, nil)
}

func (s *Session) handleAbort(msg *AbortMessage) {
	s.removePending(msg.RequestID, errors.New("client aborted request"))
}

func (s *Session) handleBinary(data []byte) error {
	if len(data) < RequestIDLength {
		return fmt.Errorf("binary frame too short: %d bytes", len(data))
	}

	chunk := data[RequestIDLength:]
	requestID := string(data[:RequestIDLength])

	s.mu.Lock()
	pr, ok := s.pending[requestID]
	s.mu.Unlock()
	if !ok {
		return nil
	}

	if len(chunk) == 0 {
		return nil
	}

	chunkCopy := append([]byte(nil), chunk...)
	if pr.enqueueChunk(chunkCopy) {
		return nil
	}

	err := errors.New("response body stream is not being consumed")
	if s.removePending(requestID, err) {
		s.sendAbort(requestID)
	}
	return err
}

func (s *Session) removePending(requestID string, err error) bool {
	s.mu.Lock()
	pr, ok := s.pending[requestID]
	if ok {
		delete(s.pending, requestID)
	}
	s.mu.Unlock()
	if !ok {
		return false
	}

	pr.mu.Lock()
	defer pr.mu.Unlock()
	if !pr.started {
		pr.done = true
		if err != nil {
			select {
			case pr.errorCh <- err:
			default:
			}
		}
		return true
	}
	if pr.bodyW == nil || pr.done {
		return true
	}
	pr.done = true
	pr.closeErr = err
	if pr.chunks != nil {
		close(pr.chunks)
		return true
	}
	if err != nil {
		_ = pr.bodyW.CloseWithError(err)
	} else {
		_ = pr.bodyW.Close()
	}
	return true
}

func (pr *pendingRequest) enqueueChunk(chunk []byte) bool {
	pr.mu.Lock()
	defer pr.mu.Unlock()
	if pr.chunks == nil || pr.done {
		return true
	}
	select {
	case pr.chunks <- chunk:
		return true
	default:
		pr.done = true
		pr.closeErr = errors.New("response body stream is not being consumed")
		close(pr.chunks)
		return false
	}
}

func (pr *pendingRequest) writeBodyChunks() {
	for chunk := range pr.chunks {
		if _, err := pr.bodyW.Write(chunk); err != nil {
			pr.mu.Lock()
			pr.done = true
			pr.closeErr = err
			pr.mu.Unlock()
			return
		}
	}

	pr.mu.Lock()
	err := pr.closeErr
	pr.mu.Unlock()
	if err != nil {
		_ = pr.bodyW.CloseWithError(err)
		return
	}
	_ = pr.bodyW.Close()
}

func (s *Session) sendAbort(requestID string) {
	ctx, cancel := context.WithTimeout(context.Background(), abortWriteTimeout)
	defer cancel()

	_ = s.writeJSON(ctx, AbortMessage{
		Type:      TypeAbort,
		RequestID: requestID,
	})
}

// writeJSON marshals v and sends it as a text frame.
func (s *Session) writeJSON(ctx context.Context, v interface{}) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("marshal: %w", err)
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.conn.Write(ctx, websocket.MessageText, data)
}

// writeBodyChunk sends a binary frame with the requestID prefix.
func (s *Session) writeBodyChunk(ctx context.Context, requestID string, chunk []byte) error {
	frame := make([]byte, RequestIDLength+len(chunk))
	copy(frame, requestID)
	copy(frame[RequestIDLength:], chunk)

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.conn.Write(ctx, websocket.MessageBinary, frame)
}

func (s *Session) pingLoop() {
	ticker := time.NewTicker(s.pingInterval())
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if err := s.writeJSON(s.ctx, PingMessage{Type: TypePing}); err != nil {
				return
			}
		case <-s.ctx.Done():
			return
		}
	}
}

func (s *Session) idleCheckLoop() {
	checkInterval := 10 * time.Second
	if s.idleTimeout > 0 && s.idleTimeout < checkInterval {
		checkInterval = s.idleTimeout
	}
	ticker := time.NewTicker(checkInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ticker.C:
			if time.Since(s.lastActivityTime()) > s.idleTimeout {
				s.logger.Printf("idle timeout, closing tunnel")
				s.Close()
				return
			}
		case <-s.ctx.Done():
			return
		}
	}
}

func (s *Session) pingInterval() time.Duration {
	const defaultPing = 30 * time.Second
	if s.idleTimeout > 0 && s.idleTimeout/2 < defaultPing {
		interval := s.idleTimeout / 2
		if interval <= 0 {
			return time.Nanosecond
		}
		return interval
	}
	return defaultPing
}

func (s *Session) lastActivityTime() time.Time {
	return time.Unix(0, s.lastActivity.Load())
}

// cleanupPending closes all pending requests when the session ends.
func (s *Session) cleanupPending() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, pr := range s.pending {
		pr.mu.Lock()
		if pr.bodyW != nil && !pr.done {
			pr.bodyW.CloseWithError(errors.New("tunnel disconnected"))
			pr.done = true
		}
		pr.mu.Unlock()
		delete(s.pending, id)
	}
}

type responseBody struct {
	reader  *io.PipeReader
	release func()
	onClose func()
}

func (b *responseBody) Read(p []byte) (int, error) {
	return b.reader.Read(p)
}

func (b *responseBody) Close() error {
	err := b.reader.Close()
	b.onClose()
	b.release()
	return err
}

func toHTTPHeader(src map[string][]string) http.Header {
	if src == nil {
		return http.Header{}
	}
	return http.Header(src)
}
