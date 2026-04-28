// Package tunnel implements the Bore tunnel WebSocket protocol, session
// management, and active tunnel registry.
//
// The protocol multiplexes multiple HTTP requests over one WebSocket
// connection by assigning each proxied request a request_id (UUID).
// Control messages (hello, request_start, response_end, etc.) are sent
// as text frames containing JSON. Body chunks are sent as binary frames
// prefixed with the request_id.
package tunnel

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/coder/websocket"
)

// ReadJSON reads a single JSON text frame from conn and unmarshals it
// into v.
func ReadJSON(ctx context.Context, conn *websocket.Conn, v any) error {
	typ, data, err := conn.Read(ctx)
	if err != nil {
		return err
	}
	if typ != websocket.MessageText {
		return fmt.Errorf("expected text message, got %v", typ)
	}
	return json.Unmarshal(data, v)
}

// WriteJSON marshals v to JSON and sends it as a text frame on conn.
func WriteJSON(ctx context.Context, conn *websocket.Conn, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return conn.Write(ctx, websocket.MessageText, data)
}

// Message types sent as text (JSON) frames.
const (
	TypeHello         = "hello"
	TypeWelcome       = "welcome"
	TypeError         = "error"
	TypeRequestStart  = "request_start"
	TypeRequestEnd    = "request_end"
	TypeResponseStart = "response_start"
	TypeResponseEnd   = "response_end"
	TypeAbort         = "abort"
	TypePing          = "ping"
	TypePong          = "pong"
)

// HelloMessage is sent by the client immediately after the WebSocket
// handshake to claim a subdomain.
type HelloMessage struct {
	Type      string `json:"type"` // "hello"
	Subdomain string `json:"subdomain"`
}

// WelcomeMessage is sent by the server after a successful hello.
type WelcomeMessage struct {
	Type    string `json:"type"` // "welcome"
	Version int    `json:"version"`
	Message string `json:"message"`
}

// ErrorMessage is sent when a request or tunnel is rejected.
type ErrorMessage struct {
	Type    string `json:"type"` // "error"
	Message string `json:"message"`
}

// RequestStartMessage begins a new proxied HTTP request from server to
// client.
type RequestStartMessage struct {
	Type      string              `json:"type"` // "request_start"
	RequestID string              `json:"request_id"`
	Method    string              `json:"method"`
	Path      string              `json:"path"`
	Headers   map[string][]string `json:"headers"`
}

// RequestEndMessage signals the end of the request body stream.
type RequestEndMessage struct {
	Type      string `json:"type"` // "request_end"
	RequestID string `json:"request_id"`
}

// ResponseStartMessage begins the proxied HTTP response from client to
// server.
type ResponseStartMessage struct {
	Type      string              `json:"type"` // "response_start"
	RequestID string              `json:"request_id"`
	Status    int                 `json:"status"`
	Headers   map[string][]string `json:"headers"`
}

// ResponseEndMessage signals the end of the response body stream.
type ResponseEndMessage struct {
	Type      string `json:"type"` // "response_end"
	RequestID string `json:"request_id"`
}

// AbortMessage cancels an in-flight request in either direction.
type AbortMessage struct {
	Type      string `json:"type"` // "abort"
	RequestID string `json:"request_id"`
}

// PingMessage is a keepalive sent by either peer.
type PingMessage struct {
	Type string `json:"type"` // "ping"
}

// PongMessage is a keepalive response.
type PongMessage struct {
	Type string `json:"type"` // "pong"
}

const (
	// ProtocolVersion is the current tunnel protocol version.
	ProtocolVersion = 1
	// RequestIDLength is the byte length of a UUID string used as the prefix
	// on binary body frames.
	RequestIDLength = 36
	// StreamChunkQueueDepth bounds per-request body buffering so one stalled
	// stream cannot block the whole tunnel read loop.
	StreamChunkQueueDepth = 16
)

func ValidateResponseStart(msg *ResponseStartMessage) error {
	if msg.Type != TypeResponseStart {
		return fmt.Errorf("expected response_start message, got %q", msg.Type)
	}
	if !ValidRequestID(msg.RequestID) {
		return fmt.Errorf("invalid request_id %q", msg.RequestID)
	}
	if !ValidResponseStatus(msg.Status) {
		return fmt.Errorf("invalid response status %d", msg.Status)
	}
	return nil
}

func ValidateResponseEnd(msg *ResponseEndMessage) error {
	if msg.Type != TypeResponseEnd {
		return fmt.Errorf("expected response_end message, got %q", msg.Type)
	}
	if !ValidRequestID(msg.RequestID) {
		return fmt.Errorf("invalid request_id %q", msg.RequestID)
	}
	return nil
}

func ValidateAbort(msg *AbortMessage) error {
	if msg.Type != TypeAbort {
		return fmt.Errorf("expected abort message, got %q", msg.Type)
	}
	if !ValidRequestID(msg.RequestID) {
		return fmt.Errorf("invalid request_id %q", msg.RequestID)
	}
	return nil
}

func ValidResponseStatus(status int) bool {
	return status >= 100 && status <= 599
}

func ValidRequestID(id string) bool {
	if len(id) != RequestIDLength {
		return false
	}
	for i, r := range id {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			switch {
			case r >= '0' && r <= '9':
			case r >= 'a' && r <= 'f':
			case r >= 'A' && r <= 'F':
			default:
				return false
			}
		}
	}
	return true
}
