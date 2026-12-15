package api

import (
	"net/http"
	"testing"

	"github.com/filegator/filegator/internal/auth"
	"github.com/filegator/filegator/internal/config"
)

func TestScriptableInlineDownloadGetsSandboxCSP(t *testing.T) {
	e := newEnv(t)
	e.addUser("alice", "pw-alice", "/alice", auth.RoleUser, auth.PermRead, auth.PermDownload)
	e.write("alice/page.html", "<script>alert(1)</script>")
	if err := e.srv.Config.Update(func(c *config.Config) error {
		c.DownloadInline = append(c.DownloadInline, "html")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	session := e.login("alice", "pw-alice")

	rec := e.do(http.MethodGet, "/api/files/download?path=/page.html", "", session)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Security-Policy"); got != "sandbox; default-src 'none'" {
		t.Errorf("Content-Security-Policy = %q, want sandbox", got)
	}
}
