package app

import (
	"strings"
	"testing"
)

// TestAPIClientRecoversFromDroppedCSRFCookie checks the client half of the
// fix: a POST refused for a missing token asks /api/auth/me to reissue the
// cookie and retries once, so a signed-in tab can recover without a reload.
func TestAPIClientRecoversFromDroppedCSRFCookie(t *testing.T) {
	source := readAsset(t, "js/modules/api.js")
	for _, want := range []string{
		`code === "csrf_failed"`,
		`url("/api/auth/me")`,
		"retried",
		"return request(path, { method, body, signal }, true)",
	} {
		if !strings.Contains(source, want) {
			t.Errorf("api.js is missing %q", want)
		}
	}
}
