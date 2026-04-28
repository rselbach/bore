package tunnel

import (
	"sync"
)

// Registry tracks active tunnel sessions keyed by subdomain.
// Only one session may own a subdomain at a time; registering a new
// session replaces the old one.
type Registry struct {
	mu       sync.RWMutex
	sessions map[string]*Session
}

// NewRegistry returns an empty active tunnel registry.
func NewRegistry() *Registry {
	return &Registry{
		sessions: make(map[string]*Session),
	}
}

// Register stores session as the active tunnel for subdomain, closing
// any previously active session for that subdomain.
func (r *Registry) Register(subdomain string, s *Session) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if prev, ok := r.sessions[subdomain]; ok {
		prev.CloseEvicted()
	}
	r.sessions[subdomain] = s
}

// Lookup returns the active tunnel session for subdomain, or nil if
// none is registered.
func (r *Registry) Lookup(subdomain string) *Session {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.sessions[subdomain]
}

// Has reports whether an active tunnel is registered for subdomain.
func (r *Registry) Has(subdomain string) bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	_, ok := r.sessions[subdomain]
	return ok
}

// Remove deletes the session for subdomain if it matches s.
func (r *Registry) Remove(subdomain string, s *Session) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cur, ok := r.sessions[subdomain]; ok && cur == s {
		delete(r.sessions, subdomain)
	}
}

// Count returns the number of active tunnels.
func (r *Registry) Count() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.sessions)
}
