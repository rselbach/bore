// Package proxy forwards public HTTP requests to active tunnel sessions
// and streams responses back.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/rselbach/bore/internal/config"
	"github.com/rselbach/bore/internal/httpheaders"
	"github.com/rselbach/bore/internal/tunnel"
)

// Handler proxies public HTTP requests to the matching tunnel session.
type Handler struct {
	cfg      *config.Config
	registry *tunnel.Registry
	logger   *log.Logger

	maxBody        int64
	requestTimeout time.Duration
}

// NewHandler creates a proxy handler backed by the provided config and
// active tunnel registry.
func NewHandler(cfg *config.Config, registry *tunnel.Registry, logger *log.Logger) (*Handler, error) {
	maxBody, err := config.ParseByteSize(cfg.Limits.MaxRequestBody)
	if err != nil {
		return nil, fmt.Errorf("parse max_request_body: %w", err)
	}

	reqTimeout, err := config.ParseNonNegativeDuration(cfg.Limits.RequestTimeout)
	if err != nil {
		return nil, fmt.Errorf("parse request_timeout: %w", err)
	}

	return &Handler{
		cfg:            cfg,
		registry:       registry,
		logger:         logger,
		maxBody:        maxBody,
		requestTimeout: reqTimeout,
	}, nil
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	subdomain, ok := config.ExtractSubdomain(r.Host, h.cfg.Server.BaseDomain)
	if !ok || !h.cfg.AllowsSubdomain(subdomain) {
		http.NotFound(w, r)
		return
	}

	sess := h.registry.Lookup(subdomain)
	if sess == nil {
		http.Error(w, fmt.Sprintf("Bore tunnel for %q is offline", subdomain), http.StatusBadGateway)
		return
	}

	ctx := r.Context()
	if h.requestTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, h.requestTimeout)
		defer cancel()
	}
	stopClosingRequestBody := closeOnContext(ctx, r.Body)
	defer stopClosingRequestBody()

	resp, err := sess.Forward(ctx, r, h.maxBody)
	if err != nil {
		if errors.Is(err, tunnel.ErrTooManyConcurrent) {
			http.Error(w, "Too many concurrent requests", http.StatusServiceUnavailable)
			return
		}
		if errors.Is(err, tunnel.ErrRequestBodyTooLarge) {
			http.Error(w, "Request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		if errors.Is(err, context.DeadlineExceeded) {
			_ = r.Body.Close()
			r.Body = http.NoBody
			r.Close = true
			w.Header().Set("Connection", "close")
			http.Error(w, "Gateway Timeout", http.StatusGatewayTimeout)
			return
		}
		h.logger.Printf("proxy forward %s %s: %v", r.Method, r.URL, err)
		http.Error(w, "Bad Gateway", http.StatusBadGateway)
		return
	}
	resp.Body = withContextBody(ctx, resp.Body)
	defer resp.Body.Close()

	httpheaders.CopyForwarded(w.Header(), resp.Header)
	w.WriteHeader(resp.Status)
	if _, err := io.Copy(w, resp.Body); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			h.logger.Printf("proxy response body timeout: %v", ctx.Err())
			return
		}
		h.logger.Printf("proxy response body copy: %v", err)
	}
}

func closeOnContext(ctx context.Context, body io.Closer) func() {
	if body == nil {
		return func() {}
	}
	stop := context.AfterFunc(ctx, func() {
		_ = body.Close()
	})
	return func() {
		stop()
	}
}

type contextBody struct {
	body io.ReadCloser
	once sync.Once
	err  error
	stop func() bool
}

func withContextBody(ctx context.Context, body io.ReadCloser) io.ReadCloser {
	if ctx.Done() == nil {
		return body
	}

	wrapped := &contextBody{
		body: body,
	}
	wrapped.stop = context.AfterFunc(ctx, func() {
		_ = wrapped.close(false)
	})
	return wrapped
}

func (b *contextBody) Read(p []byte) (int, error) {
	return b.body.Read(p)
}

func (b *contextBody) Close() error {
	return b.close(true)
}

func (b *contextBody) close(stopTimer bool) error {
	b.once.Do(func() {
		if stopTimer && b.stop != nil {
			b.stop()
		}
		b.err = b.body.Close()
	})
	return b.err
}
