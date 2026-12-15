package api

import (
	"sync"

	"github.com/filegator/filegator/internal/auth"
)

// providerHolder stores the active authentication provider. The admin can
// swap it while requests are being served, so access is synchronized.
type providerHolder struct {
	mu       sync.RWMutex
	provider auth.Provider
}

func (h *providerHolder) current() auth.Provider {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.provider
}

func (h *providerHolder) set(p auth.Provider) {
	h.mu.Lock()
	old := h.provider
	h.provider = p
	h.mu.Unlock()
	if old != nil && old != p {
		if closer, ok := old.(interface{ Close() error }); ok {
			_ = closer.Close()
		}
	}
}

// Users returns the active authentication provider.
func (s *Server) Users() auth.Provider { return s.users.current() }

// SetUsers installs a provider and closes the previous one when it owns
// resources such as a SQL connection pool.
func (s *Server) SetUsers(p auth.Provider) { s.users.set(p) }
