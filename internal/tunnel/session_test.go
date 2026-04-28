package tunnel_test

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/rselbach/bore/internal/tunnel"
)

func newSessionPair(t *testing.T, idleTimeout time.Duration, maxConcurrent int) (*tunnel.Session, *websocket.Conn, context.CancelFunc) {
	t.Helper()

	connCh := make(chan *websocket.Conn, 1)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
			return
		}
		conn.SetReadLimit(1 << 20)
		connCh <- conn
	}))
	t.Cleanup(ts.Close)

	wsURL := "ws://" + ts.Listener.Addr().String() + "/"
	clientConn, _, err := websocket.Dial(context.Background(), wsURL, nil)
	if err != nil {
		t.Fatalf("dial websocket: %v", err)
	}

	serverConn := <-connCh
	sess := tunnel.NewSession(serverConn, log.New(io.Discard, "", 0), idleTimeout, maxConcurrent)

	_, cancel := context.WithCancel(context.Background())
	go func() {
		_ = sess.Subprotocol()
	}()

	return sess, clientConn, cancel
}

func waitSessionReady(t *testing.T, client *websocket.Conn) {
	t.Helper()
	if err := tunnel.WriteJSON(context.Background(), client, tunnel.PingMessage{Type: tunnel.TypePing}); err != nil {
		t.Fatalf("send ready ping: %v", err)
	}
	var pong tunnel.PongMessage
	if err := tunnel.ReadJSON(context.Background(), client, &pong); err != nil {
		t.Fatalf("read ready pong: %v", err)
	}
}

func TestSessionPingPong(t *testing.T) {
	_, client, cancel := newSessionPair(t, 5*time.Second, 32)
	defer cancel()

	if err := tunnel.WriteJSON(context.Background(), client, tunnel.PingMessage{Type: tunnel.TypePing}); err != nil {
		t.Fatalf("send ping: %v", err)
	}

	var pong tunnel.PongMessage
	if err := tunnel.ReadJSON(context.Background(), client, &pong); err != nil {
		t.Fatalf("read pong: %v", err)
	}
	if pong.Type != tunnel.TypePong {
		t.Fatalf("pong type = %q, want %q", pong.Type, tunnel.TypePong)
	}
}

func TestSessionClose(t *testing.T) {
	sess, client, cancel := newSessionPair(t, 0, 32)
	defer cancel()

	waitSessionReady(t, client)

	sess.Close()

	// Should receive a close frame from the server.
	_, _, err := client.Read(context.Background())
	if err == nil {
		t.Fatal("expected connection to be closed after session close")
	}
}

func TestSessionCloseEvicted(t *testing.T) {
	sess, client, cancel := newSessionPair(t, 0, 32)
	defer cancel()

	waitSessionReady(t, client)

	sess.CloseEvicted()

	ctx, readCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer readCancel()
	_, _, err := client.Read(ctx)
	if err == nil {
		t.Fatal("expected connection to be closed after eviction")
	}
	cs := websocket.CloseStatus(err)
	if cs != -1 && cs != websocket.StatusGoingAway {
		t.Fatalf("close status = %d, want %d", cs, websocket.StatusGoingAway)
	}
}

func TestSessionIdleTimeoutClosesConnection(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, client, sessCancel := newSessionPair(t, 200*time.Millisecond, 32)
	defer sessCancel()

	waitSessionReady(t, client)

	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			_, _, err := client.Read(context.Background())
			if err != nil {
				return
			}
		}
	}()

	select {
	case <-closed:
	case <-ctx.Done():
		t.Fatal("timed out waiting for idle timeout to close session")
	}
}

func TestSessionPongResetsIdleTimer(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	_, client, sessCancel := newSessionPair(t, 300*time.Millisecond, 32)
	defer sessCancel()

	// Send pongs at intervals shorter than the idle timeout to stay alive.
	for i := 0; i < 5; i++ {
		time.Sleep(50 * time.Millisecond)

		if err := tunnel.WriteJSON(context.Background(), client, tunnel.PongMessage{Type: tunnel.TypePong}); err != nil {
			t.Fatalf("send pong at iteration %d: %v", i, err)
		}
	}

	// Session should still be alive — try a ping/pong roundtrip.
	if err := tunnel.WriteJSON(ctx, client, tunnel.PingMessage{Type: tunnel.TypePing}); err != nil {
		t.Fatalf("send ping after pongs: %v", err)
	}
	var pong tunnel.PongMessage
	if err := tunnel.ReadJSON(ctx, client, &pong); err != nil {
		t.Fatalf("read pong after pongs: %v", err)
	}
}

func TestSessionForwardRejectsTooManyConcurrent(t *testing.T) {
	sess, client, cancel := newSessionPair(t, 0, 1)
	defer cancel()

	waitSessionReady(t, client)

	// Start first request in background (will hang because no response).
	errCh := make(chan error, 1)
	go func() {
		req, _ := http.NewRequest("GET", "http://app.dev.example.com/", http.NoBody)
		_, err := sess.Forward(context.Background(), req, 0)
		errCh <- err
	}()

	// Read the request_start from the client side to confirm it was sent.
	var reqStart tunnel.RequestStartMessage
	if err := tunnel.ReadJSON(context.Background(), client, &reqStart); err != nil {
		t.Fatalf("read request_start: %v", err)
	}
	var reqEnd tunnel.RequestEndMessage
	if err := tunnel.ReadJSON(context.Background(), client, &reqEnd); err != nil {
		t.Fatalf("read request_end: %v", err)
	}

	// Send a second request — should be rejected (maxConcurrent=1).
	req, _ := http.NewRequest("GET", "http://app.dev.example.com/other", http.NoBody)
	_, err := sess.Forward(context.Background(), req, 0)
	if err != tunnel.ErrTooManyConcurrent {
		t.Fatalf("error = %v, want %v", err, tunnel.ErrTooManyConcurrent)
	}

	// Clean up first request by sending a response.
	if err := tunnel.WriteJSON(context.Background(), client, tunnel.ResponseStartMessage{
		Type:      tunnel.TypeResponseStart,
		RequestID: reqStart.RequestID,
		Status:    200,
	}); err != nil {
		t.Fatalf("send response_start: %v", err)
	}
	if err := tunnel.WriteJSON(context.Background(), client, tunnel.ResponseEndMessage{
		Type:      tunnel.TypeResponseEnd,
		RequestID: reqStart.RequestID,
	}); err != nil {
		t.Fatalf("send response_end: %v", err)
	}

	if err := <-errCh; err != nil {
		t.Fatalf("first request failed: %v", err)
	}
}

func TestSessionForwardRejectsInvalidResponseStatus(t *testing.T) {
	sess, client, cancel := newSessionPair(t, 0, 32)
	defer cancel()

	waitSessionReady(t, client)

	errCh := make(chan error, 1)
	go func() {
		req, _ := http.NewRequest("GET", "http://app.dev.example.com/", http.NoBody)
		_, err := sess.Forward(context.Background(), req, 0)
		errCh <- err
	}()

	var reqStart tunnel.RequestStartMessage
	if err := tunnel.ReadJSON(context.Background(), client, &reqStart); err != nil {
		t.Fatalf("read request_start: %v", err)
	}
	var reqEnd tunnel.RequestEndMessage
	if err := tunnel.ReadJSON(context.Background(), client, &reqEnd); err != nil {
		t.Fatalf("read request_end: %v", err)
	}
	if reqEnd.RequestID != reqStart.RequestID {
		t.Fatalf("request_id mismatch: %q vs %q", reqEnd.RequestID, reqStart.RequestID)
	}

	if err := tunnel.WriteJSON(context.Background(), client, tunnel.ResponseStartMessage{
		Type:      tunnel.TypeResponseStart,
		RequestID: reqStart.RequestID,
		Status:    0,
	}); err != nil {
		t.Fatalf("send response_start: %v", err)
	}

	select {
	case err := <-errCh:
		if err == nil || !strings.Contains(err.Error(), "invalid response status") {
			t.Fatalf("error = %v, want invalid response status", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Forward to reject invalid status")
	}
}

func TestSessionForwardRejectsResponseEndBeforeStart(t *testing.T) {
	sess, client, cancel := newSessionPair(t, 0, 32)
	defer cancel()

	waitSessionReady(t, client)

	errCh := make(chan error, 1)
	go func() {
		req, _ := http.NewRequest("GET", "http://app.dev.example.com/", http.NoBody)
		_, err := sess.Forward(context.Background(), req, 0)
		errCh <- err
	}()

	var reqStart tunnel.RequestStartMessage
	if err := tunnel.ReadJSON(context.Background(), client, &reqStart); err != nil {
		t.Fatalf("read request_start: %v", err)
	}
	var reqEnd tunnel.RequestEndMessage
	if err := tunnel.ReadJSON(context.Background(), client, &reqEnd); err != nil {
		t.Fatalf("read request_end: %v", err)
	}
	if reqEnd.RequestID != reqStart.RequestID {
		t.Fatalf("request_id mismatch: %q vs %q", reqEnd.RequestID, reqStart.RequestID)
	}

	if err := tunnel.WriteJSON(context.Background(), client, tunnel.ResponseEndMessage{
		Type:      tunnel.TypeResponseEnd,
		RequestID: reqStart.RequestID,
	}); err != nil {
		t.Fatalf("send response_end: %v", err)
	}

	select {
	case err := <-errCh:
		if err == nil || !strings.Contains(err.Error(), "response_end before response_start") {
			t.Fatalf("error = %v, want response_end before response_start", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Forward to reject malformed response")
	}
}

type blockingReader struct {
	done <-chan struct{}
}

func (r blockingReader) Read([]byte) (int, error) {
	<-r.done
	return 0, io.EOF
}

func TestSessionForwardTimesOutSlowRequestBody(t *testing.T) {
	sess, client, cancel := newSessionPair(t, 0, 32)
	defer cancel()

	waitSessionReady(t, client)

	unblockBody := make(chan struct{})
	defer close(unblockBody)

	ctx, cancelForward := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelForward()

	errCh := make(chan error, 1)
	go func() {
		req, _ := http.NewRequestWithContext(ctx, "POST", "http://app.dev.example.com/", io.NopCloser(blockingReader{
			done: unblockBody,
		}))
		_, err := sess.Forward(ctx, req, 0)
		errCh <- err
	}()

	var reqStart tunnel.RequestStartMessage
	if err := tunnel.ReadJSON(context.Background(), client, &reqStart); err != nil {
		t.Fatalf("read request_start: %v", err)
	}

	select {
	case err := <-errCh:
		if err != context.DeadlineExceeded {
			t.Fatalf("error = %v, want %v", err, context.DeadlineExceeded)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Forward to reject slow body")
	}
}

func TestSessionStalledResponseBodyDoesNotBlockReadLoop(t *testing.T) {
	sess, client, cancel := newSessionPair(t, 0, 32)
	defer cancel()

	waitSessionReady(t, client)

	respCh := make(chan *tunnel.ProxyResponse, 1)
	errCh := make(chan error, 1)
	go func() {
		req, _ := http.NewRequest("GET", "http://app.dev.example.com/", http.NoBody)
		resp, err := sess.Forward(context.Background(), req, 0)
		if err != nil {
			errCh <- err
			return
		}
		respCh <- resp
	}()

	var reqStart tunnel.RequestStartMessage
	if err := tunnel.ReadJSON(context.Background(), client, &reqStart); err != nil {
		t.Fatalf("read request_start: %v", err)
	}
	var reqEnd tunnel.RequestEndMessage
	if err := tunnel.ReadJSON(context.Background(), client, &reqEnd); err != nil {
		t.Fatalf("read request_end: %v", err)
	}
	if reqEnd.RequestID != reqStart.RequestID {
		t.Fatalf("request_id mismatch: %q vs %q", reqEnd.RequestID, reqStart.RequestID)
	}

	if err := tunnel.WriteJSON(context.Background(), client, tunnel.ResponseStartMessage{
		Type:      tunnel.TypeResponseStart,
		RequestID: reqStart.RequestID,
		Status:    http.StatusOK,
	}); err != nil {
		t.Fatalf("send response_start: %v", err)
	}

	var resp *tunnel.ProxyResponse
	select {
	case resp = <-respCh:
		defer resp.Body.Close()
	case err := <-errCh:
		t.Fatalf("Forward returned error: %v", err)
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for response")
	}

	for i := 0; i < tunnel.StreamChunkQueueDepth+2; i++ {
		frame := make([]byte, tunnel.RequestIDLength+1)
		copy(frame, reqStart.RequestID)
		frame[tunnel.RequestIDLength] = byte(i)
		writeCtx, writeCancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
		err := client.Write(writeCtx, websocket.MessageBinary, frame)
		writeCancel()
		if err != nil {
			t.Fatalf("send body frame %d: %v", i, err)
		}
	}

	if err := tunnel.WriteJSON(context.Background(), client, tunnel.PingMessage{Type: tunnel.TypePing}); err != nil {
		t.Fatalf("send ping: %v", err)
	}

	readCtx, readCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer readCancel()
	for {
		typ, data, err := client.Read(readCtx)
		if err != nil {
			t.Fatalf("read after stalled body: %v", err)
		}
		if typ != websocket.MessageText {
			continue
		}
		var base struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(data, &base); err != nil {
			t.Fatalf("unmarshal message type: %v", err)
		}
		if base.Type == tunnel.TypePong {
			return
		}
	}
}
