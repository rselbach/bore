package tunnel

import (
	"crypto/rand"
	"encoding/base32"
	"errors"
	"strings"
	"sync"
)

type Registry struct {
	mu       sync.RWMutex
	sessions map[string]*Session
}

func NewRegistry() *Registry {
	return &Registry{sessions: make(map[string]*Session)}
}

func (r *Registry) Register(session *Session) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.sessions[session.ID]; exists {
		return errors.New("tunnel already exists")
	}
	r.sessions[session.ID] = session
	return nil
}

func (r *Registry) Unregister(id string, session *Session) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.sessions[id] == session {
		delete(r.sessions, id)
	}
}

func (r *Registry) Get(id string) (*Session, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	session, ok := r.sessions[id]
	return session, ok
}

func RandomID(length int) (string, error) {
	byteLen := (length*5 + 7) / 8
	raw := make([]byte, byteLen)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	encoded := strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(raw))
	if len(encoded) > length {
		encoded = encoded[:length]
	}
	return encoded, nil
}
