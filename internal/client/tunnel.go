package client

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rselbach/bore/internal/tunnel"
	"nhooyr.io/websocket"
	"nhooyr.io/websocket/wsjson"
)

type TunnelClient struct {
	serverURL string
	token     string
	host      string
	port      int
	out       io.Writer

	conn    *websocket.Conn
	writeMu sync.Mutex

	streamMu sync.Mutex
	streams  map[string]*localStream
}

type localStream struct {
	id       string
	head     tunnel.Frame
	bodyCh   chan tunnel.BodyChunk
	done     chan struct{}
	doneOnce sync.Once
}

func NewTunnelClient(serverURL, token, host string, port int, out io.Writer) *TunnelClient {
	return &TunnelClient{
		serverURL: strings.TrimRight(serverURL, "/"),
		token:     token,
		host:      host,
		port:      port,
		out:       out,
		streams:   make(map[string]*localStream),
	}
}

func (c *TunnelClient) Run(ctx context.Context) error {
	wsURL, err := websocketURL(c.serverURL, "/api/tunnels/connect")
	if err != nil {
		return err
	}

	conn, resp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": []string{"Bearer " + c.token}},
	})
	if err != nil {
		if resp != nil {
			return fmt.Errorf("connect tunnel websocket: %s", resp.Status)
		}
		return fmt.Errorf("connect tunnel websocket: %w", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "client exiting")
	c.conn = conn

	var hello tunnel.Frame
	if err := wsjson.Read(ctx, c.conn, &hello); err != nil {
		return fmt.Errorf("read tunnel hello: %w", err)
	}
	if hello.Type != tunnel.FrameHello {
		return fmt.Errorf("expected hello frame, got %q", hello.Type)
	}
	fmt.Fprintf(c.out, "Forwarding %s -> http://%s:%d\n", hello.PublicURL, c.host, c.port)

	for {
		var frame tunnel.Frame
		if err := wsjson.Read(ctx, c.conn, &frame); err != nil {
			c.closeStreams()
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		c.handleFrame(ctx, frame)
	}
}

func (c *TunnelClient) handleFrame(ctx context.Context, frame tunnel.Frame) {
	switch frame.Type {
	case tunnel.FrameRequestHead:
		stream := &localStream{
			id:     frame.StreamID,
			head:   frame,
			bodyCh: make(chan tunnel.BodyChunk, 32),
			done:   make(chan struct{}),
		}
		c.streamMu.Lock()
		c.streams[stream.id] = stream
		c.streamMu.Unlock()
		go c.handleStream(ctx, stream)
	case tunnel.FrameRequestBody:
		stream := c.getStream(frame.StreamID)
		if stream == nil {
			return
		}
		data, err := tunnel.DecodeData(frame.Data)
		if err != nil {
			_ = c.sendError(ctx, frame.StreamID, err)
			c.removeStream(frame.StreamID)
			return
		}
		select {
		case stream.bodyCh <- tunnel.BodyChunk{Data: data, EOF: frame.EOF}:
		case <-ctx.Done():
		case <-stream.done:
		}
	default:
		_ = c.sendError(ctx, frame.StreamID, fmt.Errorf("unsupported frame type %q", frame.Type))
	}
}

func (c *TunnelClient) handleStream(ctx context.Context, stream *localStream) {
	start := time.Now()
	status := 0
	defer func() {
		c.removeStream(stream.id)
		if status > 0 {
			fmt.Fprintf(c.out, "%s %s %d %s\n", stream.head.Method, stream.head.URL, status, time.Since(start).Round(time.Millisecond))
		}
	}()

	localConn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(c.host, strconv.Itoa(c.port)))
	if err != nil {
		status = http.StatusBadGateway
		_ = c.sendSyntheticResponse(ctx, stream.id, status, "local service is unavailable\n")
		return
	}
	defer localConn.Close()

	if isUpgrade(stream.head) {
		status = c.handleUpgrade(ctx, stream, localConn)
		return
	}
	status = c.handleHTTP(ctx, stream, localConn)
}

func (c *TunnelClient) handleHTTP(ctx context.Context, stream *localStream, localConn net.Conn) int {
	req, err := requestFromFrame(stream.head, c.requestBody(stream))
	if err != nil {
		_ = c.sendError(ctx, stream.id, err)
		return 0
	}
	if !hasRequestBody(stream.head) {
		req.Body = http.NoBody
		go drainBody(stream)
	}

	writeErr := make(chan error, 1)
	go func() {
		writeErr <- req.Write(localConn)
	}()

	select {
	case err := <-writeErr:
		if err != nil {
			_ = c.sendSyntheticResponse(ctx, stream.id, http.StatusBadGateway, "local service request failed\n")
			return http.StatusBadGateway
		}
	case <-ctx.Done():
		return 0
	}

	resp, err := http.ReadResponse(bufio.NewReader(localConn), req)
	if err != nil {
		_ = c.sendSyntheticResponse(ctx, stream.id, http.StatusBadGateway, "local service response failed\n")
		return http.StatusBadGateway
	}
	defer resp.Body.Close()

	if err := c.sendResponse(ctx, stream.id, resp); err != nil {
		return resp.StatusCode
	}
	return resp.StatusCode
}

func (c *TunnelClient) handleUpgrade(ctx context.Context, stream *localStream, localConn net.Conn) int {
	req, err := requestFromFrame(stream.head, http.NoBody)
	if err != nil {
		_ = c.sendError(ctx, stream.id, err)
		return 0
	}
	req.ContentLength = 0

	if err := req.Write(localConn); err != nil {
		_ = c.sendSyntheticResponse(ctx, stream.id, http.StatusBadGateway, "local websocket request failed\n")
		return http.StatusBadGateway
	}

	reader := bufio.NewReader(localConn)
	resp, err := http.ReadResponse(reader, req)
	if err != nil {
		_ = c.sendSyntheticResponse(ctx, stream.id, http.StatusBadGateway, "local websocket response failed\n")
		return http.StatusBadGateway
	}
	defer resp.Body.Close()

	if err := c.sendResponseHead(ctx, stream.id, resp); err != nil {
		return resp.StatusCode
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		_ = c.streamResponseBody(ctx, stream.id, resp.Body)
		return resp.StatusCode
	}

	errc := make(chan error, 2)
	go func() {
		for {
			select {
			case chunk := <-stream.bodyCh:
				if len(chunk.Data) > 0 {
					if _, err := localConn.Write(chunk.Data); err != nil {
						errc <- err
						return
					}
				}
				if chunk.EOF {
					errc <- nil
					return
				}
			case <-stream.done:
				errc <- nil
				return
			case <-ctx.Done():
				errc <- ctx.Err()
				return
			}
		}
	}()
	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, err := reader.Read(buf)
			if n > 0 {
				if sendErr := c.sendResponseBody(ctx, stream.id, buf[:n], false); sendErr != nil {
					errc <- sendErr
					return
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) {
					_ = c.sendResponseBody(ctx, stream.id, nil, true)
					errc <- nil
					return
				}
				errc <- err
				return
			}
		}
	}()

	<-errc
	return resp.StatusCode
}

func (c *TunnelClient) requestBody(stream *localStream) io.ReadCloser {
	reader, writer := io.Pipe()
	go func() {
		for {
			select {
			case chunk := <-stream.bodyCh:
				if len(chunk.Data) > 0 {
					if _, err := writer.Write(chunk.Data); err != nil {
						return
					}
				}
				if chunk.EOF {
					_ = writer.Close()
					return
				}
			case <-stream.done:
				_ = writer.CloseWithError(errors.New("stream closed"))
				return
			}
		}
	}()
	return reader
}

func (c *TunnelClient) sendResponse(ctx context.Context, streamID string, resp *http.Response) error {
	if err := c.sendResponseHead(ctx, streamID, resp); err != nil {
		return err
	}
	return c.streamResponseBody(ctx, streamID, resp.Body)
}

func (c *TunnelClient) sendResponseHead(ctx context.Context, streamID string, resp *http.Response) error {
	return c.writeFrame(ctx, tunnel.Frame{
		Type:     tunnel.FrameResponseHead,
		StreamID: streamID,
		Status:   resp.StatusCode,
		Header:   cloneHeader(resp.Header),
	})
}

func (c *TunnelClient) streamResponseBody(ctx context.Context, streamID string, body io.Reader) error {
	buf := make([]byte, 32*1024)
	for {
		n, err := body.Read(buf)
		if n > 0 {
			if sendErr := c.sendResponseBody(ctx, streamID, buf[:n], false); sendErr != nil {
				return sendErr
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return c.sendResponseBody(ctx, streamID, nil, true)
			}
			return err
		}
	}
}

func (c *TunnelClient) sendResponseBody(ctx context.Context, streamID string, data []byte, eof bool) error {
	return c.writeFrame(ctx, tunnel.Frame{
		Type:     tunnel.FrameResponseBody,
		StreamID: streamID,
		Data:     tunnel.EncodeData(data),
		EOF:      eof,
	})
}

func (c *TunnelClient) sendSyntheticResponse(ctx context.Context, streamID string, status int, body string) error {
	if err := c.writeFrame(ctx, tunnel.Frame{
		Type:     tunnel.FrameResponseHead,
		StreamID: streamID,
		Status:   status,
		Header: http.Header{
			"Content-Type":   []string{"text/plain; charset=utf-8"},
			"Content-Length": []string{strconv.Itoa(len(body))},
		},
	}); err != nil {
		return err
	}
	return c.sendResponseBody(ctx, streamID, []byte(body), true)
}

func (c *TunnelClient) sendError(ctx context.Context, streamID string, err error) error {
	return c.writeFrame(ctx, tunnel.Frame{
		Type:     tunnel.FrameError,
		StreamID: streamID,
		Error:    err.Error(),
	})
}

func (c *TunnelClient) writeFrame(ctx context.Context, frame tunnel.Frame) error {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return wsjson.Write(ctx, c.conn, frame)
}

func (c *TunnelClient) getStream(id string) *localStream {
	c.streamMu.Lock()
	defer c.streamMu.Unlock()
	return c.streams[id]
}

func (c *TunnelClient) removeStream(id string) {
	c.streamMu.Lock()
	stream := c.streams[id]
	delete(c.streams, id)
	c.streamMu.Unlock()
	if stream != nil {
		stream.doneOnce.Do(func() {
			close(stream.done)
		})
	}
}

func (c *TunnelClient) closeStreams() {
	c.streamMu.Lock()
	streams := c.streams
	c.streams = make(map[string]*localStream)
	c.streamMu.Unlock()
	for _, stream := range streams {
		stream.doneOnce.Do(func() {
			close(stream.done)
		})
	}
}

func requestFromFrame(frame tunnel.Frame, body io.ReadCloser) (*http.Request, error) {
	targetURL, err := url.ParseRequestURI(frame.URL)
	if err != nil {
		return nil, err
	}
	req := &http.Request{
		Method:           frame.Method,
		URL:              targetURL,
		Proto:            frame.Proto,
		ProtoMajor:       1,
		ProtoMinor:       1,
		Header:           cloneHeader(frame.Header),
		Body:             body,
		Host:             frame.Host,
		ContentLength:    frame.ContentLength,
		TransferEncoding: append([]string(nil), frame.TransferEncoding...),
	}
	if req.Proto == "" {
		req.Proto = "HTTP/1.1"
	}
	return req, nil
}

func hasRequestBody(frame tunnel.Frame) bool {
	return frame.ContentLength != 0 || len(frame.TransferEncoding) > 0
}

func isUpgrade(frame tunnel.Frame) bool {
	return strings.EqualFold(frame.Header.Get("Upgrade"), "websocket") && strings.Contains(strings.ToLower(frame.Header.Get("Connection")), "upgrade")
}

func drainBody(stream *localStream) {
	for {
		select {
		case chunk := <-stream.bodyCh:
			if chunk.EOF {
				return
			}
		case <-stream.done:
			return
		}
	}
}

func cloneHeader(header http.Header) http.Header {
	cloned := make(http.Header, len(header))
	for key, values := range header {
		for _, value := range values {
			cloned.Add(key, value)
		}
	}
	return cloned
}

func websocketURL(serverURL, path string) (string, error) {
	parsed, err := url.Parse(serverURL)
	if err != nil {
		return "", err
	}
	switch parsed.Scheme {
	case "http":
		parsed.Scheme = "ws"
	case "https":
		parsed.Scheme = "wss"
	default:
		return "", fmt.Errorf("server URL must start with http:// or https://")
	}
	parsed.Path = path
	parsed.RawQuery = ""
	return parsed.String(), nil
}
