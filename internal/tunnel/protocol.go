// Package tunnel implements the Bore tunnel WebSocket protocol, session
// management, and active tunnel registry.
//
// The protocol multiplexes multiple HTTP requests over one WebSocket
// connection by assigning each proxied request a request_id (UUID).
// Control messages (hello, request_start, response_end, etc.) are sent
// as text frames containing JSON. Body chunks are sent as binary frames
// prefixed with the request_id.
package tunnel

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
	Type          string `json:"type"` // "hello"
	Subdomain     string `json:"subdomain"`
	ClientVersion string `json:"client_version"`
}

// WelcomeMessage is sent by the server after a successful hello.
type WelcomeMessage struct {
	Type    string `json:"type"` // "welcome"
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

// RequestIDLength is the byte length of a UUID string used as the prefix
// on binary body frames.
const RequestIDLength = 36
