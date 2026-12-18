package app

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/filegator/filegator/internal/config"
)

func TestFrameAncestorsSetsCSPAndFrameHeader(t *testing.T) {
	t.Run("configured origin", func(t *testing.T) {
		a := newAppWithConfig(t, "", func(c *config.Config) {
			c.Security.FrameAncestors = "'self' https://wiki.example.com"
		})
		rec := get(a, "/")
		csp := rec.Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, "frame-ancestors 'self' https://wiki.example.com") {
			t.Errorf("CSP = %q", csp)
		}
		if got := rec.Header().Get("X-Frame-Options"); got != "" {
			t.Errorf("X-Frame-Options = %q, want omitted when another origin is allowed", got)
		}
	})

	t.Run("none", func(t *testing.T) {
		a := newAppWithConfig(t, "", func(c *config.Config) {
			c.Security.FrameAncestors = "'none'"
		})
		rec := get(a, "/")
		if !strings.Contains(rec.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
			t.Errorf("CSP = %q", rec.Header().Get("Content-Security-Policy"))
		}
		if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
			t.Errorf("X-Frame-Options = %q, want DENY", got)
		}
	})

	t.Run("explicit header wins", func(t *testing.T) {
		a := newAppWithConfig(t, "", func(c *config.Config) {
			c.Security.FrameAncestors = "'self' https://wiki.example.com"
			c.Security.Headers = map[string]string{"x-frame-options": "SAMEORIGIN"}
		})
		rec := get(a, "/")
		if got := rec.Header().Get("X-Frame-Options"); got != "SAMEORIGIN" {
			t.Errorf("X-Frame-Options = %q, want configured SAMEORIGIN", got)
		}
	})
}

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
	if !strings.Contains(csp, "frame-ancestors 'self'") {
		t.Errorf("CSP missing default frame-ancestors: %q", csp)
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
