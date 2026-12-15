package api

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/filegator/filegator/internal/auth"
	"github.com/filegator/filegator/internal/config"
	"github.com/filegator/filegator/internal/logger"
	"github.com/filegator/filegator/internal/storage/local"
)

// enableSharing turns the feature on with a fixed test key and a one-hour
// lifetime, then installs the manager the handlers use.
func enableSharing(t *testing.T, e *env, allowUsers bool) {
	t.Helper()
	if err := e.srv.Config.Update(func(c *config.Config) error {
		c.Sharing.Enabled = true
		c.Sharing.AllowUsers = allowUsers
		c.Sharing.Lifetime = 3600
		c.Sharing.Key = strings.Repeat("ab", 32)
		return nil
	}); err != nil {
		t.Fatalf("enable sharing: %v", err)
	}
	if err := e.srv.ReloadShareManager(); err != nil {
		t.Fatalf("reload share manager: %v", err)
	}
}

type shareCreated struct {
	Token     string `json:"token"`
	ExpiresAt string `json:"expires_at"`
}

// createLink asks the server for a link and returns the token.
func createLink(t *testing.T, e *env, session, path string) string {
	t.Helper()
	rec := e.do(http.MethodPost, "/api/shares", `{"path":"`+path+`"}`, session)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create share: status %d body %s", rec.Code, rec.Body)
	}
	var created shareCreated
	decode(t, rec, &created)
	if created.Token == "" || created.ExpiresAt == "" {
		t.Fatalf("create share returned %+v", created)
	}
	return created.Token
}

func TestShareCreateAndDownload(t *testing.T) {
	e := newEnv(t)
	e.addUser("alice", "pw-alice", "/alice", auth.RoleUser, auth.PermRead, auth.PermDownload)
	enableSharing(t, e, true)
	session := e.login("alice", "pw-alice")

	token := createLink(t, e, session, "/docs/report.txt")

	// Metadata is public: no session is sent.
	rec := e.do(http.MethodGet, "/api/share/"+token, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("metadata: status %d body %s", rec.Code, rec.Body)
	}
	var meta ShareMetadata
	decode(t, rec, &meta)
	if meta.Name != "report.txt" || meta.SharedBy != "alice" {
		t.Errorf("metadata = %+v", meta)
	}
	if meta.Size != int64(len("alice report")) {
		t.Errorf("size = %d", meta.Size)
	}
	if meta.Kind != "file" {
		t.Errorf("kind = %q", meta.Kind)
	}
	// The full storage path and the owner's login are not part of the public
	// description.
	if strings.Contains(rec.Body.String(), "alice/docs") || strings.Contains(rec.Body.String(), "/alice") {
		t.Errorf("metadata leaks the storage path: %s", rec.Body)
	}
	if strings.Contains(rec.Body.String(), token) {
		t.Errorf("metadata echoes the token: %s", rec.Body)
	}

	rec = e.do(http.MethodGet, "/s/"+token+"/download", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("download: status %d body %s", rec.Code, rec.Body)
	}
	if rec.Body.String() != "alice report" {
		t.Errorf("body = %q", rec.Body)
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.Contains(got, "attachment") {
		t.Errorf("disposition = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("cache-control = %q", got)
	}
}

func TestShareCreateRequiresDownload(t *testing.T) {
	e := newEnv(t)
	e.addUser("alice", "pw-alice", "/alice", auth.RoleUser, auth.PermRead)
	enableSharing(t, e, true)
	session := e.login("alice", "pw-alice")

	rec := e.do(http.MethodPost, "/api/shares", `{"path":"/docs/report.txt"}`, session)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestShareCreateRequiresLogin(t *testing.T) {
	e := newEnv(t)
	enableSharing(t, e, true)

	rec := e.do(http.MethodPost, "/api/shares", `{"path":"/top.txt"}`, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", rec.Code)
	}
}

func TestShareCreateRefusedForGuest(t *testing.T) {
	e := newEnv(t)
	e.setGuestPermissions(auth.PermRead, auth.PermDownload)
	enableSharing(t, e, true)

	// No session: the anonymous visitor is the guest, which holds "download"
	// but has no accountable owner.
	rec := e.do(http.MethodPost, "/api/shares", `{"path":"/top.txt"}`, "")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "guest") {
		t.Errorf("body = %s", rec.Body)
	}
}

func TestShareCreateRejectsDirectoryAndOutsideHome(t *testing.T) {
	e := newEnv(t)
	e.addUser("alice", "pw-alice", "/alice", auth.RoleUser, auth.PermRead, auth.PermDownload)
	enableSharing(t, e, true)
	session := e.login("alice", "pw-alice")

	rec := e.do(http.MethodPost, "/api/shares", `{"path":"/docs"}`, session)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("directory: status = %d, want 400", rec.Code)
	}
	// Another account's home is outside alice's scope.
	rec = e.do(http.MethodPost, "/api/shares", `{"path":"/../bob/secret.txt"}`, session)
	if rec.Code != http.StatusForbidden {
		t.Errorf("traversal: status = %d, want 403", rec.Code)
	}
	// An unknown path is a 404, not a share.
	rec = e.do(http.MethodPost, "/api/shares", `{"path":"/nope.txt"}`, session)
	if rec.Code != http.StatusNotFound {
		t.Errorf("missing: status = %d, want 404", rec.Code)
	}
}

func TestShareForcedDownload(t *testing.T) {
	e := newEnv(t)
	e.addUser("alice", "pw-alice", "/alice", auth.RoleUser, auth.PermRead, auth.PermDownload)
	e.write("alice/docs/pic.png", "png bytes")
	enableSharing(t, e, true)
	session := e.login("alice", "pw-alice")
	token := createLink(t, e, session, "/docs/pic.png")

	// An image is inline by default: opening the link shows it in the tab.
	rec := e.do(http.MethodGet, "/s/"+token+"/download", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("view: status %d body %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.Contains(got, "inline") {
		t.Errorf("view disposition = %q", got)
	}
	if got := rec.Header().Get("Content-Type"); got != "image/png" {
		t.Errorf("view content type = %q", got)
	}

	// ?download=1 is the separate button: the same file is saved.
	rec = e.do(http.MethodGet, "/s/"+token+"/download?download=1", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("download: status %d body %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Content-Disposition"); !strings.Contains(got, "attachment") {
		t.Errorf("download disposition = %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("download cache-control = %q", got)
	}
	if rec.Body.String() != "png bytes" {
		t.Errorf("body = %q", rec.Body)
	}
}

func TestShareDisabledStopsCreationAndUse(t *testing.T) {
	e := newEnv(t)
	e.addUser("alice", "pw-alice", "/alice", auth.RoleUser, auth.PermRead, auth.PermDownload)
	enableSharing(t, e, true)
	session := e.login("alice", "pw-alice")
	token := createLink(t, e, session, "/docs/report.txt")

	if err := e.srv.Config.Update(func(c *config.Config) error {
		c.Sharing.Enabled = false
		c.Sharing.Key = ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.srv.ReloadShareManager(); err != nil {
		t.Fatal(err)
	}

	rec := e.do(http.MethodPost, "/api/shares", `{"path":"/docs/report.txt"}`, session)
	if rec.Code != http.StatusForbidden {
		t.Errorf("creation: status = %d, want 403", rec.Code)
	}
	for _, path := range []string{"/api/share/" + token, "/s/" + token + "/download"} {
		rec := e.do(http.MethodGet, path, "", "")
		if rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", path, rec.Code)
		}
	}
}

func TestShareKeyRotationInvalidatesLinks(t *testing.T) {
	e := newEnv(t)
	e.addUser("alice", "pw-alice", "/alice", auth.RoleUser, auth.PermRead, auth.PermDownload)
	enableSharing(t, e, true)
	session := e.login("alice", "pw-alice")
	token := createLink(t, e, session, "/docs/report.txt")

	if err := e.srv.Config.Update(func(c *config.Config) error {
		c.Sharing.Key = strings.Repeat("cd", 32)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.srv.ReloadShareManager(); err != nil {
		t.Fatal(err)
	}

	rec := e.do(http.MethodGet, "/api/share/"+token, "", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestShareBoundToStorageBackend(t *testing.T) {
	e := newEnv(t)
	e.addUser("alice", "pw-alice", "/alice", auth.RoleUser, auth.PermRead, auth.PermDownload)
	enableSharing(t, e, true)
	session := e.login("alice", "pw-alice")
	token := createLink(t, e, session, "/docs/report.txt")

	other, err := local.NewRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	e.srv.SetRoot(other, other.Dir())

	rec := e.do(http.MethodGet, "/api/share/"+token, "", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404 after a storage switch", rec.Code)
	}
}

func TestShareFileGone(t *testing.T) {
	e := newEnv(t)
	e.addUser("alice", "pw-alice", "/alice", auth.RoleUser, auth.PermRead, auth.PermDownload)
	enableSharing(t, e, true)
	session := e.login("alice", "pw-alice")
	token := createLink(t, e, session, "/docs/report.txt")

	if err := os.Remove(filepath.Join(e.root.Dir(), "alice", "docs", "report.txt")); err != nil {
		t.Fatal(err)
	}
	rec := e.do(http.MethodGet, "/api/share/"+token, "", "")
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), CodeShareGone) {
		t.Fatalf("metadata: status %d body %s", rec.Code, rec.Body)
	}
	rec = e.do(http.MethodGet, "/s/"+token+"/download", "", "")
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), CodeShareGone) {
		t.Fatalf("download: status %d body %s", rec.Code, rec.Body)
	}
}

func TestShareShowsDisplayNameOnly(t *testing.T) {
	e := newEnv(t)
	e.addUser("alice", "pw-alice", "/alice", auth.RoleUser, auth.PermRead, auth.PermDownload)
	user, err := e.srv.Users().Find("alice")
	if err != nil {
		t.Fatal(err)
	}
	user.Name = "Alice Wonderland"
	if _, err := e.srv.Users().Update("alice", user, ""); err != nil {
		t.Fatal(err)
	}
	enableSharing(t, e, true)
	session := e.login("alice", "pw-alice")
	token := createLink(t, e, session, "/docs/report.txt")

	rec := e.do(http.MethodGet, "/api/share/"+token, "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body %s", rec.Code, rec.Body)
	}
	var meta ShareMetadata
	decode(t, rec, &meta)
	if meta.SharedBy != "Alice Wonderland" {
		t.Errorf("shared_by = %q", meta.SharedBy)
	}
	// The login name is for logs and admin inspection, not the recipient.
	if strings.Contains(rec.Body.String(), `"alice"`) {
		t.Errorf("metadata exposes the login name: %s", rec.Body)
	}
}

func TestShareAllowUsersRestrictsToAdmins(t *testing.T) {
	e := newEnv(t)
	e.addUser("alice", "pw-alice", "/alice", auth.RoleUser, auth.PermRead, auth.PermDownload)
	e.addUser("root", "pw-root", "/", auth.RoleAdmin, auth.AllPermissions...)
	enableSharing(t, e, false)

	alice := e.login("alice", "pw-alice")
	rec := e.do(http.MethodPost, "/api/shares", `{"path":"/docs/report.txt"}`, alice)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("user: status = %d, want 403", rec.Code)
	}

	root := e.login("root", "pw-root")
	rec = e.do(http.MethodPost, "/api/shares", `{"path":"/alice/docs/report.txt"}`, root)
	if rec.Code != http.StatusCreated {
		t.Fatalf("admin: status = %d body %s", rec.Code, rec.Body)
	}
}

func TestShareTamperedTokenIsNotFound(t *testing.T) {
	e := newEnv(t)
	e.addUser("alice", "pw-alice", "/alice", auth.RoleUser, auth.PermRead, auth.PermDownload)
	enableSharing(t, e, true)
	session := e.login("alice", "pw-alice")
	token := createLink(t, e, session, "/docs/report.txt")

	for _, broken := range []string{token + "x", strings.Replace(token, "v1.", "v2.", 1), "not-a-token"} {
		rec := e.do(http.MethodGet, "/api/share/"+broken, "", "")
		if rec.Code != http.StatusNotFound {
			t.Errorf("%q: status = %d, want 404", broken, rec.Code)
		}
	}
}

func TestShareCapabilities(t *testing.T) {
	e := newEnv(t)
	enableSharing(t, e, false)

	rec := e.do(http.MethodGet, "/api/capabilities", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var caps Capabilities
	decode(t, rec, &caps)
	if !caps.SharingEnabled {
		t.Error("sharing_enabled is false while sharing is on")
	}
	if caps.SharingAllowUsers {
		t.Error("sharing_allow_users is true while users are restricted")
	}
}

// TestShareTokenNeverLogged is the important one: the token is a working
// credential, so neither the metadata path nor the download path may copy it
// into the event log.
func TestShareTokenNeverLogged(t *testing.T) {
	e, logPath := logEnv(t)
	e.addUser("alice", "pw-alice", "/alice", auth.RoleUser, auth.PermRead, auth.PermDownload)
	enableSharing(t, e, true)
	session := e.login("alice", "pw-alice")
	token := createLink(t, e, session, "/docs/report.txt")

	if rec := e.do(http.MethodGet, "/api/share/"+token, "", ""); rec.Code != http.StatusOK {
		t.Fatalf("metadata: %d", rec.Code)
	}
	if rec := e.do(http.MethodGet, "/s/"+token+"/download", "", ""); rec.Code != http.StatusOK {
		t.Fatalf("download: %d", rec.Code)
	}

	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), token) {
		t.Fatal("the share token was written to the event log")
	}

	records := events(t, logPath)
	grant, err := e.srv.OpenShare(token)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, record := range records {
		if record["event"] != logger.EventShareAccessed {
			continue
		}
		paths = append(paths, record["path"].(string))
		if record["id"] != grant.ID {
			t.Errorf("access entry id = %v, want %s", record["id"], grant.ID)
		}
		if record["owner"] != "alice" {
			t.Errorf("access entry owner = %v", record["owner"])
		}
	}
	if len(paths) != 2 {
		t.Fatalf("access paths = %v, want the metadata and download entries", paths)
	}
	for _, p := range paths {
		if p != "/api/share/[redacted]" && p != "/s/[redacted]" {
			t.Errorf("unredacted access path %q", p)
		}
	}
}
