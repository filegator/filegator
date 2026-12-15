package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestIndexServesCSPWithInlineScriptHashes(t *testing.T) {
	a := newAppWithConfig(t, "", nil)
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'self'") {
		t.Errorf("CSP missing default-src: %q", csp)
	}
	if got := strings.Count(csp, "'sha256-"); got < 2 {
		t.Errorf("CSP has %d inline script hashes, want at least 2: %q", got, csp)
	}
	script := csp
	if i := strings.Index(csp, "style-src"); i >= 0 {
		script = csp[:i]
	}
	if strings.Contains(script, "'unsafe-inline'") {
		t.Errorf("script-src allows unsafe-inline: %q", csp)
	}
}
