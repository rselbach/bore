package tunnel

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"nhooyr.io/websocket"
)

type fakeConn struct {
	reads  chan Frame
	writes chan Frame
}

func newFakeConn() *fakeConn {
	return &fakeConn{
		reads:  make(chan Frame, 8),
		writes: make(chan Frame, 8),
	}
}

func (c *fakeConn) ReadFrame(ctx context.Context) (Frame, error) {
	select {
	case frame := <-c.reads:
		return frame, nil
	case <-ctx.Done():
		return Frame{}, ctx.Err()
	}
}

func (c *fakeConn) WriteFrame(ctx context.Context, frame Frame) error {
	select {
	case c.writes <- frame:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (c *fakeConn) Close(code websocket.StatusCode, reason string) error {
	return nil
}

func TestRoundTripStreamsRequestBodyBeforeResponse(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	conn := newFakeConn()
	session := New("test-tunnel", 1, "https://test.example.com", conn, slog.Default())
	go session.Run(ctx)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://example.com/submit", strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	req.Host = "abc.bore.rselbach.com"

	respCh := make(chan *http.Response, 1)
	errCh := make(chan error, 1)
	go func() {
		resp, err := session.RoundTrip(ctx, req)
		if err != nil {
			errCh <- err
			return
		}
		respCh <- resp
	}()

	head := <-conn.writes
	if head.Type != FrameRequestHead {
		t.Fatalf("first frame type = %q, want %q", head.Type, FrameRequestHead)
	}

	body := <-conn.writes
	if body.Type != FrameRequestBody {
		t.Fatalf("second frame type = %q, want %q", body.Type, FrameRequestBody)
	}
	data, err := DecodeData(body.Data)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello" {
		t.Fatalf("request body = %q, want hello", string(data))
	}

	conn.reads <- Frame{Type: FrameResponseHead, StreamID: head.StreamID, Status: http.StatusOK, Header: http.Header{"Content-Type": []string{"text/plain"}}}
	conn.reads <- Frame{Type: FrameResponseBody, StreamID: head.StreamID, Data: EncodeData([]byte("ok")), EOF: true}

	select {
	case err := <-errCh:
		t.Fatal(err)
	case resp := <-respCh:
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("status = %d, want 200", resp.StatusCode)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if string(body) != "ok" {
			t.Fatalf("response body = %q, want ok", string(body))
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
