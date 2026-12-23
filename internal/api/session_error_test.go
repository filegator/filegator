package api

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/filegator/filegator/internal/auth"
)

// findErrorProvider delegates to a real provider but makes Find fail, like an
// LDAP or SQL backend outage.
type findErrorProvider struct {
	auth.Provider
	err error
}

func (p findErrorProvider) Find(string) (*auth.User, error) { return nil, p.err }

func TestProviderErrorDoesNotBecomeGuest(t *testing.T) {
	e := guestEnv(t, auth.PermRead)
	e.addUser("alice", "pw", "/alice", auth.RoleUser, auth.PermRead)
	session := e.login("alice", "pw")

	e.srv.SetUsers(findErrorProvider{
		Provider: e.srv.Users(),
		err:      errors.New("directory unavailable"),
	})

	rec := e.do(http.MethodGet, "/api/auth/me", "", session)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503 rather than a guest fallback (body %s)", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), `"guest"`) {
		t.Errorf("provider error was served as the guest: %s", rec.Body)
	}
}
