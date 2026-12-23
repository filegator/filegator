package app

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/filegator/filegator/internal/config"
)

func TestShareLandingPageIsServedPublicly(t *testing.T) {
	a := newTestApp(t)
	rec := get(a, "/s/some-token")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "<html") {
		t.Fatalf("the landing page did not serve the interface: %s", rec.Body)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Errorf("Referrer-Policy = %q", got)
	}
	if got := rec.Header().Get("X-Robots-Tag"); !strings.Contains(got, "noindex") {
		t.Errorf("X-Robots-Tag = %q", got)
	}
}

func TestSharingKeyIsGeneratedOnStart(t *testing.T) {
	a := newAppWithConfig(t, "", func(c *config.Config) {
		c.Sharing.Enabled = true
	})
	key := a.config.Get().Sharing.Key
	if len(key) != 64 {
		t.Fatalf("sharing key = %q, want 64 hex characters", key)
	}
	if a.config.ReadOnly() {
		t.Skip("the configuration is read-only; persistence cannot be asserted")
	}

	// A second start must reuse the saved key, or every link would die on a
	// restart.
	store, err := config.Load(a.config.Path())
	if err != nil {
		t.Fatal(err)
	}
	again, err := New(store, "")
	if err != nil {
		t.Fatalf("second New: %v", err)
	}
	defer again.Close()
	if got := again.config.Get().Sharing.Key; got != key {
		t.Errorf("restart generated a different key: %q", got)
	}
}

// A share URL is a credential, so the IP-block log must not record it even
// though the request is refused before any handler runs. Both the public
// landing/download path and the metadata endpoint carry the token in the path.
func TestBlockedSharePathIsRedacted(t *testing.T) {
	cases := []struct {
		path     string
		redacted string
	}{
		{"/s/secret-token", "/s/[redacted]"},
		{"/s/secret-token/download", "/s/[redacted]"},
		{"/api/share/secret-token", "/api/share/[redacted]"},
	}
	for _, tc := range cases {
		t.Run(tc.path, func(t *testing.T) {
			logPath := filepath.Join(t.TempDir(), "app.log")
			a := newAppWithConfig(t, "", func(c *config.Config) {
				c.Security.IPDenylist = []string{"192.0.2.1"}
				c.Logging.Enabled = true
				c.Logging.File = logPath
			})

			rec := httptest.NewRecorder()
			a.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.path, nil))
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403", rec.Code)
			}

			data, err := os.ReadFile(logPath)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), "secret-token") {
				t.Fatalf("the blocked share token reached the log: %s", data)
			}
			if !strings.Contains(string(data), tc.redacted) {
				t.Errorf("the log does not show a redacted share path: %s", data)
			}
			if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("blocked response X-Content-Type-Options = %q, want nosniff", got)
			}
			if got := rec.Header().Get("X-Frame-Options"); got != "SAMEORIGIN" {
				t.Errorf("blocked response X-Frame-Options = %q, want SAMEORIGIN", got)
			}
		})
	}
}
