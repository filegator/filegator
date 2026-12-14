package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/filegator/filegator/internal/auth"
	"github.com/filegator/filegator/internal/config"
	"github.com/filegator/filegator/internal/security"
)

// TestMeReissuesDroppedCSRFCookie reproduces the reported failure: the session
// cookie is persistent, the CSRF cookie is not, so a returning browser was
// signed in but every POST answered "csrf token missing or invalid", including
// sharing a file and saving the sharing settings.
func TestMeReissuesDroppedCSRFCookie(t *testing.T) {
	e := newEnv(t)
	e.addUser("alice", "pw-alice", "/alice", auth.RoleUser, auth.PermRead, auth.PermDownload)
	if err := e.srv.Config.Update(func(c *config.Config) error {
		c.Security.CSRFProtection = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	enableSharing(t, e, true)

	// Login sets a CSRF cookie, but the browser has lost it; keep only the
	// session cookie, which is what reopening the browser looks like.
	session := e.login("alice", "pw-alice")

	share := func(csrf string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "/api/shares",
			strings.NewReader(`{"path":"/docs/report.txt"}`))
		r.RemoteAddr = "127.0.0.1:12345"
		r.AddCookie(&http.Cookie{Name: security.CookieName, Value: session})
		if csrf != "" {
			r.AddCookie(&http.Cookie{Name: security.CSRFCookieName, Value: csrf})
			r.Header.Set(security.CSRFHeader, csrf)
		}
		rec := httptest.NewRecorder()
		e.router.ServeHTTP(rec, r)
		return rec
	}

	// The broken state is real: no CSRF cookie means the POST is refused.
	if rec := share(""); rec.Code != http.StatusForbidden {
		t.Fatalf("without a CSRF cookie: status %d, want 403", rec.Code)
	}

	// The page's first request must hand a new token back even though the
	// session itself is still valid.
	rec := e.do(http.MethodGet, "/api/auth/me", "", session)
	if rec.Code != http.StatusOK {
		t.Fatalf("me: status %d body %s", rec.Code, rec.Body)
	}
	var csrf string
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == security.CSRFCookieName {
			csrf = cookie.Value
		}
	}
	if csrf == "" {
		t.Fatal("me did not reissue the CSRF cookie for a valid session")
	}

	if rec := share(csrf); rec.Code != http.StatusCreated {
		t.Fatalf("after me reissued the token: status %d body %s", rec.Code, rec.Body)
	}
}
