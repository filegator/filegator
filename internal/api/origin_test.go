package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/filegator/filegator/internal/auth"
	"github.com/filegator/filegator/internal/config"
)

func TestCrossOriginLoginAndLogoutRefused(t *testing.T) {
	e := newEnv(t)
	e.addUser("alice", "pw-alice", "/alice", auth.RoleUser, auth.PermRead)
	body := `{"username":"alice","password":"pw-alice"}`

	rec := e.doWithHeaders(http.MethodPost, "/api/auth/login", body, "", map[string]string{
		"Origin": "https://evil.example",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin login: status %d, want 403", rec.Code)
	}

	rec = e.doWithHeaders(http.MethodPost, "/api/auth/login", body, "", map[string]string{
		"Origin":         "http://example.com",
		"Sec-Fetch-Site": "same-origin",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("same-origin login: status %d body %s", rec.Code, rec.Body)
	}
	session := e.login("alice", "pw-alice")

	rec = e.doWithHeaders(http.MethodPost, "/api/auth/logout", "", session, map[string]string{
		"Referer": "https://evil.example/page",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin logout: status %d, want 403", rec.Code)
	}
	if got := e.do(http.MethodGet, "/api/auth/me", "", session); got.Code != http.StatusOK {
		t.Errorf("session ended by a cross-origin logout: status %d", got.Code)
	}
}

// A handoff is followed from the external application's origin, so a
// cross-site Referer or Sec-Fetch-Site is expected and must still work.
func TestSSOCrossOriginHandoffAllowed(t *testing.T) {
	app := config.SSOApplication{Name: "panel", Secret: ssoSecret, Mode: config.SSOModeExisting}
	e := ssoEnv(t, app)
	table := handoffURL("panel", time.Now().Add(time.Minute).Unix(), "admin", "n1", ssoSecret)

	rec := e.doWithHeaders(http.MethodGet, table, "", "", map[string]string{
		"Referer":        "https://portal.example/",
		"Sec-Fetch-Site": "cross-site",
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("cross-site handoff: status %d, want 303 (body %s)", rec.Code, rec.Body)
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
}

func TestHandoffIsNoStore(t *testing.T) {
	app := config.SSOApplication{Name: "panel", Secret: ssoSecret, Mode: config.SSOModeExisting}
	e := ssoEnv(t, app)
	rec := e.do(http.MethodGet, handoffURL("panel", time.Now().Add(time.Minute).Unix(), "admin", "n1", ssoSecret), "", "")
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}
}
