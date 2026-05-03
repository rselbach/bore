package tunnel

import (
	"encoding/base64"
	"net/http"
)

const (
	FrameHello        = "hello"
	FrameRequestHead  = "request_head"
	FrameRequestBody  = "request_body"
	FrameResponseHead = "response_head"
	FrameResponseBody = "response_body"
	FrameError        = "error"
)

type Frame struct {
	Type             string      `json:"type"`
	StreamID         string      `json:"stream_id,omitempty"`
	URL              string      `json:"url,omitempty"`
	Method           string      `json:"method,omitempty"`
	Proto            string      `json:"proto,omitempty"`
	Header           http.Header `json:"header,omitempty"`
	Host             string      `json:"host,omitempty"`
	RemoteAddr       string      `json:"remote_addr,omitempty"`
	ContentLength    int64       `json:"content_length,omitempty"`
	TransferEncoding []string    `json:"transfer_encoding,omitempty"`
	Status           int         `json:"status,omitempty"`
	Data             string      `json:"data,omitempty"`
	EOF              bool        `json:"eof,omitempty"`
	TunnelID         string      `json:"tunnel_id,omitempty"`
	PublicURL        string      `json:"public_url,omitempty"`
	Error            string      `json:"error,omitempty"`
}

func EncodeData(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	return base64.StdEncoding.EncodeToString(data)
}

func DecodeData(data string) ([]byte, error) {
	if data == "" {
		return nil, nil
	}
	return base64.StdEncoding.DecodeString(data)
}
