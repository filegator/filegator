package admin

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/filegator/filegator/internal/auth"
	"github.com/filegator/filegator/internal/config"
	"github.com/filegator/filegator/internal/share"
)

func getSharing(t *testing.T, w *testEnv) SharingView {
	t.Helper()
	rec := w.do(http.MethodGet, "/api/admin/sharing", "", w.session)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET sharing: status %d body %s", rec.Code, rec.Body)
	}
	var view SharingView
	decode(t, rec, &view)
	return view
}

func TestAdminSharingDefaults(t *testing.T) {
	w := adminEnv(t)
	view := getSharing(t, w)
	if view.Enabled {
		t.Error("sharing is enabled by default")
	}
	if !view.AllowUsers {
		t.Error("users may not share by default")
	}
	if view.Lifetime != config.DefaultSharingLifetime {
		t.Errorf("lifetime = %d", view.Lifetime)
	}
	if view.KeyFingerprint != "" {
		t.Errorf("a key fingerprint exists before sharing was enabled: %q", view.KeyFingerprint)
	}
}

func TestAdminSharingEnableGeneratesKey(t *testing.T) {
	w := adminEnv(t)
	rec := w.submit("/api/admin/sharing", `{"enabled":true}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body)
	}
	var view SharingView
	decode(t, rec, &view)
	if !view.Enabled {
		t.Error("sharing is not enabled")
	}
	if len(view.KeyFingerprint) != 8 {
		t.Errorf("fingerprint = %q", view.KeyFingerprint)
	}
	cfg := w.srv.Config.Get()
	key, err := cfg.SharingKeyBytes()
	if err != nil {
		t.Fatal(err)
	}
	if len(key) != share.KeyBytes {
		t.Errorf("stored key is %d bytes", len(key))
	}
	// The manager was rebuilt from the saved key: a token it issues must open.
	manager, err := share.NewManager(key)
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := manager.Issue(share.Spec{
		Kind:     share.KindFile,
		Path:     "/top.txt",
		Backend:  share.BackendFingerprint(w.srv.StorageDescription()),
		Owner:    "root",
		Lifetime: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.srv.OpenShare(token); err != nil {
		t.Fatalf("a token issued with the stored key does not open: %v", err)
	}
}

func TestAdminSharingDisableClearsKey(t *testing.T) {
	w := adminEnv(t)
	if rec := w.submit("/api/admin/sharing", `{"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", rec.Code, rec.Body)
	}
	if rec := w.submit("/api/admin/sharing", `{"enabled":false}`); rec.Code != http.StatusOK {
		t.Fatalf("disable: %d %s", rec.Code, rec.Body)
	}
	view := getSharing(t, w)
	if view.Enabled || view.KeyFingerprint != "" {
		t.Errorf("after disabling: %+v", view)
	}
	if key := w.srv.Config.Get().Sharing.Key; key != "" {
		t.Errorf("the key survived disabling: %q", key)
	}
}

func TestAdminSharingRotateInvalidates(t *testing.T) {
	w := adminEnv(t)
	if rec := w.submit("/api/admin/sharing", `{"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", rec.Code, rec.Body)
	}
	before := getSharing(t, w).KeyFingerprint

	w.addUser("alice", "pw-alice", "/alice", auth.RoleUser, auth.PermRead, auth.PermDownload)
	session := w.login("alice", "pw-alice")
	rec := w.post("/api/shares", `{"path":"/docs/report.txt"}`, session, w.csrf)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create share: %d %s", rec.Code, rec.Body)
	}
	var created struct {
		Token string `json:"token"`
	}
	decode(t, rec, &created)

	rec = w.submit("/api/admin/sharing/rotate", `{}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("rotate: %d %s", rec.Code, rec.Body)
	}
	after := getSharing(t, w).KeyFingerprint
	if after == "" || after == before {
		t.Errorf("fingerprint before %q after %q", before, after)
	}
	rec = w.do(http.MethodGet, "/api/share/"+created.Token, "", "")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("the old link still works: status %d", rec.Code)
	}
}

func TestAdminSharingRotateRequiresEnabled(t *testing.T) {
	w := adminEnv(t)
	if rec := w.submit("/api/admin/sharing/rotate", `{}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestAdminSharingInspect(t *testing.T) {
	w := adminEnv(t)
	if rec := w.submit("/api/admin/sharing", `{"enabled":true}`); rec.Code != http.StatusOK {
		t.Fatalf("enable: %d %s", rec.Code, rec.Body)
	}
	w.addUser("alice", "pw-alice", "/alice", auth.RoleUser, auth.PermRead, auth.PermDownload)
	session := w.login("alice", "pw-alice")
	rec := w.post("/api/shares", `{"path":"/docs/report.txt"}`, session, w.csrf)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var created struct {
		Token string `json:"token"`
	}
	decode(t, rec, &created)

	rec = w.submit("/api/admin/sharing/inspect",
		`{"url":"https://files.example.test/s/`+created.Token+`/download?x=1"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("inspect: %d %s", rec.Code, rec.Body)
	}
	var result InspectResult
	decode(t, rec, &result)
	if result.Name != "report.txt" || result.Path != "/alice/docs/report.txt" ||
		result.Owner != "alice" || result.Kind != share.KindFile {
		t.Errorf("result = %+v", result)
	}
}

func TestAdminSharingInspectRejectsGarbage(t *testing.T) {
	w := adminEnv(t)
	rec := w.submit("/api/admin/sharing/inspect", `{"url":"not a link"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestAdminSharingLifetimeValidation(t *testing.T) {
	w := adminEnv(t)
	rec := w.submit("/api/admin/sharing", `{"lifetime":0}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
	if got := w.srv.Config.Get().Sharing.Lifetime; got == 0 {
		t.Error("the invalid lifetime reached the configuration")
	}
}

func TestAdminSharingRequiresAdmin(t *testing.T) {
	e := newEnv(t)
	e.addUser("bob", "pw", "/bob", auth.RoleUser, auth.PermRead)
	session := e.login("bob", "pw")
	rec := e.do(http.MethodGet, "/api/admin/sharing", "", session)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rec.Code)
	}
}

func TestAdminSharingReadOnlyStillApplies(t *testing.T) {
	w := adminEnv(t)
	w.makeConfigReadOnly()

	rec := w.submit("/api/admin/sharing", `{"enabled":true}`)
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "read_only_config") {
		t.Errorf("body = %s", rec.Body)
	}
	// The running server uses the change even though it will be lost.
	got := w.srv.Config.Get().Sharing
	if !got.Enabled || got.Key == "" {
		t.Fatalf("in-memory sharing = %+v", got)
	}
}
