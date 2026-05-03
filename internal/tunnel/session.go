package tunnel

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sync"

	"github.com/google/uuid"
)

type Session struct {
	ID        string
	UserID    int64
	PublicURL string

	conn   Conn
	logger *slog.Logger

	writeMu sync.Mutex
	mu      sync.Mutex
	streams map[string]*Stream
	closed  bool
}

type Stream struct {
	id      string
	session *Session

	headCh chan *http.Response
	bodyCh chan BodyChunk
	errCh  chan error
	once   sync.Once
}

type BodyChunk struct {
	Data []byte
	EOF  bool
}

func New(id string, userID int64, publicURL string, conn Conn, logger *slog.Logger) *Session {
	return &Session{
		ID:        id,
		UserID:    userID,
		PublicURL: publicURL,
		conn:      conn,
		logger:    logger,
		streams:   make(map[string]*Stream),
	}
}

func (s *Session) SendHello(ctx context.Context) error {
	return s.write(ctx, Frame{
		Type:      FrameHello,
		TunnelID:  s.ID,
		PublicURL: s.PublicURL,
	})
}

func (s *Session) Run(ctx context.Context) {
	for {
		frame, err := s.conn.ReadFrame(ctx)
		if err != nil {
			s.closeAll(err)
			return
		}
		s.dispatch(frame)
	}
}

func (s *Session) RoundTrip(ctx context.Context, req *http.Request) (*http.Response, error) {
	stream, err := s.OpenStream(ctx, req)
	if err != nil {
		return nil, err
	}

	go func() {
		buf := make([]byte, 32*1024)
		for {
			n, readErr := req.Body.Read(buf)
			if n > 0 {
				if err := stream.SendRequestBody(ctx, buf[:n], false); err != nil {
					return
				}
			}
			if readErr != nil {
				_ = stream.SendRequestBody(ctx, nil, true)
				return
			}
		}
	}()

	resp, err := stream.WaitResponse(ctx)
	if err != nil {
		stream.Close()
		return nil, err
	}
	resp.Body = stream.bodyReader(ctx)
	return resp, nil
}

func (s *Session) OpenStream(ctx context.Context, req *http.Request) (*Stream, error) {
	stream := &Stream{
		id:      uuid.NewString(),
		session: s,
		headCh:  make(chan *http.Response, 1),
		bodyCh:  make(chan BodyChunk, 16),
		errCh:   make(chan error, 1),
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, errors.New("tunnel is closed")
	}
	s.streams[stream.id] = stream
	s.mu.Unlock()

	head := Frame{
		Type:             FrameRequestHead,
		StreamID:         stream.id,
		Method:           req.Method,
		URL:              req.URL.RequestURI(),
		Proto:            req.Proto,
		Header:           cloneHeader(req.Header),
		Host:             req.Host,
		RemoteAddr:       req.RemoteAddr,
		ContentLength:    req.ContentLength,
		TransferEncoding: append([]string(nil), req.TransferEncoding...),
	}
	if err := s.write(ctx, head); err != nil {
		stream.Close()
		return nil, err
	}

	return stream, nil
}

func (stream *Stream) WaitResponse(ctx context.Context) (*http.Response, error) {
	select {
	case resp := <-stream.headCh:
		return resp, nil
	case err := <-stream.errCh:
		stream.Close()
		return nil, err
	case <-ctx.Done():
		stream.Close()
		return nil, ctx.Err()
	}
}

func (s *Session) write(ctx context.Context, frame Frame) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return s.conn.WriteFrame(ctx, frame)
}

func (s *Session) dispatch(frame Frame) {
	if frame.Type == FrameError && frame.StreamID == "" {
		s.logger.Error("tunnel client error", "error", frame.Error)
		return
	}

	stream := s.getStream(frame.StreamID)
	if stream == nil {
		return
	}

	switch frame.Type {
	case FrameResponseHead:
		stream.headCh <- &http.Response{
			StatusCode: frame.Status,
			Status:     http.StatusText(frame.Status),
			Proto:      "HTTP/1.1",
			ProtoMajor: 1,
			ProtoMinor: 1,
			Header:     cloneHeader(frame.Header),
			Body:       io.NopCloser(bytes.NewReader(nil)),
		}
	case FrameResponseBody:
		data, err := DecodeData(frame.Data)
		if err != nil {
			stream.fail(err)
			return
		}
		stream.bodyCh <- BodyChunk{Data: data, EOF: frame.EOF}
		if frame.EOF {
			stream.Close()
		}
	case FrameError:
		stream.fail(errors.New(frame.Error))
	}
}

func (s *Session) getStream(id string) *Stream {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.streams[id]
}

func (s *Session) removeStream(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.streams, id)
}

func (s *Session) closeAll(err error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	streams := make([]*Stream, 0, len(s.streams))
	for _, stream := range s.streams {
		streams = append(streams, stream)
	}
	s.streams = make(map[string]*Stream)
	s.mu.Unlock()

	for _, stream := range streams {
		stream.fail(err)
	}
}

func (stream *Stream) SendRequestBody(ctx context.Context, data []byte, eof bool) error {
	return stream.session.write(ctx, Frame{
		Type:     FrameRequestBody,
		StreamID: stream.id,
		Data:     EncodeData(data),
		EOF:      eof,
	})
}

func (stream *Stream) ResponseBody() <-chan BodyChunk {
	return stream.bodyCh
}

func (stream *Stream) Close() {
	stream.once.Do(func() {
		stream.session.removeStream(stream.id)
		close(stream.bodyCh)
	})
}

func (stream *Stream) fail(err error) {
	select {
	case stream.errCh <- err:
	default:
	}
	stream.Close()
}

func (stream *Stream) bodyReader(ctx context.Context) io.ReadCloser {
	reader, writer := io.Pipe()
	go func() {
		for {
			select {
			case chunk, ok := <-stream.bodyCh:
				if !ok {
					_ = writer.Close()
					return
				}
				if len(chunk.Data) > 0 {
					if _, err := writer.Write(chunk.Data); err != nil {
						return
					}
				}
				if chunk.EOF {
					_ = writer.Close()
					return
				}
			case err := <-stream.errCh:
				_ = writer.CloseWithError(err)
				return
			case <-ctx.Done():
				_ = writer.CloseWithError(ctx.Err())
				return
			}
		}
	}()
	return reader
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
