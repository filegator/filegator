package api

import (
	"net/http"
	"testing"

	"github.com/filegator/filegator/internal/auth"
)

func TestAPIResponsesAreNoStore(t *testing.T) {
	e := newEnv(t)
	e.addUser("alice", "pw-alice", "/alice", auth.RoleUser, auth.PermRead, auth.PermDownload)
	session := e.login("alice", "pw-alice")

	rec := e.do(http.MethodGet, "/api/files?path=/", "", session)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := rec.Header().Get("Vary"); got != "Cookie" {
		t.Errorf("Vary = %q, want Cookie", got)
	}
}
