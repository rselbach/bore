package tunnel

import (
	"context"
	"net/http"

	"nhooyr.io/websocket"
	"nhooyr.io/websocket/wsjson"
)

const (
	CloseNormal        = websocket.StatusNormalClosure
	CloseInternalError = websocket.StatusInternalError
	CloseTryAgainLater = websocket.StatusTryAgainLater
)

type Conn interface {
	ReadFrame(ctx context.Context) (Frame, error)
	WriteFrame(ctx context.Context, frame Frame) error
	Close(code websocket.StatusCode, reason string) error
}

type Upgrader interface {
	Accept(w http.ResponseWriter, r *http.Request) (Conn, error)
}

type NhooyrUpgrader struct{}

func (NhooyrUpgrader) Accept(w http.ResponseWriter, r *http.Request) (Conn, error) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		return nil, err
	}
	return &nhooyrConn{conn: conn}, nil
}

type nhooyrConn struct {
	conn *websocket.Conn
}

func (c *nhooyrConn) ReadFrame(ctx context.Context) (Frame, error) {
	var frame Frame
	err := wsjson.Read(ctx, c.conn, &frame)
	return frame, err
}

func (c *nhooyrConn) WriteFrame(ctx context.Context, frame Frame) error {
	return wsjson.Write(ctx, c.conn, frame)
}

func (c *nhooyrConn) Close(code websocket.StatusCode, reason string) error {
	return c.conn.Close(code, reason)
}
