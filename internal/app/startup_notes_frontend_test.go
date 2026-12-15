package app

import (
	"io/fs"
	"os"
	"strings"
	"testing"
)

// TestStartupNotesAreShownToAdministrators guards the path from the server to
// the notice bar: the notes arrive on the admin-only status response and are
// rendered only after that request succeeds.
func TestStartupNotesAreShownToAdministrators(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		data, err := fs.ReadFile(frontendRoot(), name)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	app := read("js/app.js")
	if strings.Contains(app, "startup_notes") {
		t.Error("app.js must not read startup notes from the public config")
	}

	notices := read("js/modules/notices.js")
	if !strings.Contains(notices, "export function startupNotices(notes)") {
		t.Fatal("notices.js should expose startupNotices()")
	}
	// Start-up notices first: they describe the server, the rest describe
	// settings the administrator can change.
	if !strings.Contains(notices, "current = [...startupNotices(status.startup_notes), ...noticesFor(status)];") {
		t.Error("the notice bar should render the admin status startup notes before the other status notices")
	}
	if strings.Contains(notices, "startNotes") {
		t.Error("notices.js still keeps startup notes outside the admin status response")
	}
	// They come back from an admin-only request, so a regular user sees
	// nothing: the render happens after api.adminStatus() succeeded.
	status := strings.Index(notices, "await api.adminStatus()")
	render := strings.Index(notices, "startupNotices(status.startup_notes)")
	if status < 0 || render < 0 || render < status {
		t.Error("startup notes must only be rendered for administrators, after the status request succeeds")
	}
}

// TestStartupNotesKeysAreStable pins the keys clients could act on, so a rename
// is a deliberate change rather than a typo in a string concatenation. The
// keys live next to the code that raises them, so the assertion covers both
// files.
func TestStartupNotesKeysAreStable(t *testing.T) {
	var source strings.Builder
	for _, name := range []string{"startup_notes.go", "app.go", "auth.go", "storage.go"} {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		source.Write(data)
	}
	for _, key := range []string{
		`"config.missing"`, `"config.created"`, `"config.no_session_key"`,
		`"config.read_only"`, `"config.unreadable"`,
		`"storage.created"`, `"users.created"`, `"users.builtin"`, `"users.unwritable"`,
	} {
		if !strings.Contains(source.String(), key) {
			t.Errorf("no startup note uses the key %s any more", key)
		}
	}
}
