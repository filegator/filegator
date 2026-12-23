package api

import (
	"bufio"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/filegator/filegator/internal/auth"
	"github.com/filegator/filegator/internal/config"
	"github.com/filegator/filegator/internal/logger"
	"github.com/filegator/filegator/internal/security"
	"github.com/filegator/filegator/internal/storage"
)

// logEnv returns an environment whose server writes events to a temp file.
//
// The file is returned so a test can read records back.
func logEnv(t *testing.T) (*env, string) {
	t.Helper()
	e := newEnv(t)

	path := filepath.Join(t.TempDir(), "app.log")
	eventLog, err := logger.New(logger.Config{File: path, Level: "debug"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { eventLog.Close() })
	e.srv.Log = eventLog
	return e, path
}

// events reads the log file back as decoded records.
func events(t *testing.T, path string) []map[string]any {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		t.Fatal(err)
	}
	defer f.Close()

	var out []map[string]any
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 16*1024), 1<<20)
	for scanner.Scan() {
		var record map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &record); err != nil {
			t.Fatalf("line is not JSON: %q", scanner.Text())
		}
		out = append(out, record)
	}
	return out
}

// findEvent returns the first record with the given event name.
func findEvent(records []map[string]any, name string) map[string]any {
	for _, record := range records {
		if record["event"] == name {
			return record
		}
	}
	return nil
}

func TestLogsUnexpectedStorageError(t *testing.T) {
	e, path := logEnv(t)
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/files?path=/docs", nil)
	r.RemoteAddr = "127.0.0.1:12345"

	e.srv.writeStorageError(rec, r, nil, "read directory", "/docs", errors.New("disk exploded"))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	record := findEvent(events(t, path), logger.EventServerError)
	if record == nil {
		t.Fatal("unexpected storage error was not logged")
	}
	if record["operation"] != "read directory" {
		t.Errorf("operation = %v", record["operation"])
	}
	if record["path"] != "/docs" {
		t.Errorf("path = %v", record["path"])
	}
	if record["level"] != "ERROR" {
		t.Errorf("level = %v, want ERROR", record["level"])
	}
}

func TestLogsStorageSentinelErrors(t *testing.T) {
	cases := []struct {
		err   error
		event string
		code  int
	}{
		{storage.ErrPermission, logger.EventStoragePermission, http.StatusForbidden},
		{storage.ErrOutsideScope, logger.EventStorageOutside, http.StatusForbidden},
		{storage.ErrOutsideRoot, logger.EventStorageOutside, http.StatusForbidden},
		{storage.ErrInvalidPath, logger.EventStorageInvalidPath, http.StatusBadRequest},
		{storage.ErrInsufficientStorage, logger.EventStorageLowSpace, http.StatusInsufficientStorage},
		{storage.ErrUnsupported, logger.EventStorageUnsupported, http.StatusBadRequest},
	}
	for _, tc := range cases {
		t.Run(tc.event, func(t *testing.T) {
			e, path := logEnv(t)
			rec := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/api/files?path=/docs", nil)
			r.RemoteAddr = "127.0.0.1:12345"
			u := &auth.User{Username: "alice"}

			e.srv.writeStorageError(rec, r, u, "read directory", "/docs", tc.err)
			if rec.Code != tc.code {
				t.Fatalf("status = %d, want %d", rec.Code, tc.code)
			}
			record := findEvent(events(t, path), tc.event)
			if record == nil {
				t.Fatalf("%s was not logged", tc.event)
			}
			if record["level"] != "WARN" {
				t.Errorf("level = %v, want WARN", record["level"])
			}
			if record["operation"] != "read directory" || record["path"] != "/docs" {
				t.Errorf("operation/path = %v/%v", record["operation"], record["path"])
			}
			if record["user"] != "alice" {
				t.Errorf("user = %v, want alice", record["user"])
			}
		})
	}
}

func TestLogsPermissionDeniedOnCopyMoveAndZip(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("cannot test permission errors as root")
	}
	cases := []struct {
		name string
		path string
		body string
	}{
		{"copy", "/api/files/copy", `{"paths":["/top.txt"],"target":"/alice/docs"}`},
		{"move", "/api/files/move", `{"paths":["/top.txt"],"target":"/alice/docs"}`},
		{"zip", "/api/files/zip", `{"paths":["/alice/docs"],"destination":"/","name":"out.zip"}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e, path := logEnv(t)
			session := e.login("admin", "admin123")
			locked := filepath.Join(e.root.Dir(), "alice", "docs")
			if err := os.Chmod(locked, 0); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

			rec := e.do(http.MethodPost, tc.path, tc.body, session)
			if rec.Code != http.StatusForbidden {
				t.Fatalf("status = %d, want 403 body %s", rec.Code, rec.Body)
			}
			record := findEvent(events(t, path), logger.EventStoragePermission)
			if record == nil {
				t.Fatalf("%s: permission error was not logged", tc.name)
			}
			if record["user"] != "admin" {
				t.Errorf("%s: user = %v, want admin", tc.name, record["user"])
			}
			if record["operation"] == "" || record["path"] == "" {
				t.Errorf("%s: operation/path missing: %v", tc.name, record)
			}
		})
	}
}

func TestDoesNotLogRoutineStorageErrors(t *testing.T) {
	e, path := logEnv(t)
	rec := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "/api/files?path=/docs", nil)
	r.RemoteAddr = "127.0.0.1:12345"
	e.srv.writeStorageError(rec, r, &auth.User{Username: "alice"}, "stat", "/docs", storage.ErrNotFound)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
	if records := events(t, path); len(records) != 0 {
		t.Errorf("routine not-found was logged: %v", records)
	}
}

func TestLogsSuccessfulLogin(t *testing.T) {
	e, path := logEnv(t)
	e.login("admin", "admin123")

	record := findEvent(events(t, path), logger.EventLogin)
	if record == nil {
		t.Fatal("successful login was not logged")
	}
	if record["user"] != "admin" {
		t.Errorf("user = %v", record["user"])
	}
	if record["ip"] != "127.0.0.1" {
		t.Errorf("ip = %v", record["ip"])
	}
}

func TestLogsFailedLogin(t *testing.T) {
	e, path := logEnv(t)
	e.do(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"wrong"}`, "")

	record := findEvent(events(t, path), logger.EventLoginFailed)
	if record == nil {
		t.Fatal("failed login was not logged")
	}
	if record["level"] != "WARN" {
		t.Errorf("level = %v, want WARN", record["level"])
	}
	if record["user"] != "admin" {
		t.Errorf("user = %v, want the attempted account", record["user"])
	}
	// The password must never reach the log.
	if _, present := record["password"]; present {
		t.Error("password field was logged")
	}
}

func TestLogsLockout(t *testing.T) {
	e, path := logEnv(t)
	// The environment allows three attempts.
	for i := 0; i < 4; i++ {
		e.do(http.MethodPost, "/api/auth/login", `{"username":"admin","password":"wrong"}`, "")
	}

	if findEvent(events(t, path), logger.EventLoginLocked) == nil {
		t.Fatal("lockout was not logged")
	}
}

func TestLogsLogout(t *testing.T) {
	e, path := logEnv(t)
	session := e.login("admin", "admin123")
	e.do(http.MethodPost, "/api/auth/logout", "", session)

	record := findEvent(events(t, path), logger.EventLogout)
	if record == nil || record["user"] != "admin" {
		t.Fatalf("record = %v", record)
	}
}

func TestLogsPermissionDenied(t *testing.T) {
	e, path := logEnv(t)
	e.addUser("reader", "pw", "/alice", auth.RoleUser, auth.PermRead)
	session := e.login("reader", "pw")

	e.do(http.MethodPost, "/api/files/delete", `{"paths":["/notes.md"]}`, session)

	record := findEvent(events(t, path), logger.EventPermissionDenied)
	if record == nil {
		t.Fatal("permission denial was not logged")
	}
	if record["user"] != "reader" {
		t.Errorf("user = %v", record["user"])
	}
}

func TestLogsFileOperations(t *testing.T) {
	e, path := logEnv(t)
	e.addUser("writer", "pw", "/alice", auth.RoleUser,
		auth.PermRead, auth.PermWrite, auth.PermDownload)
	session := e.login("writer", "pw")

	e.do(http.MethodPost, "/api/files/create", `{"parent":"/","name":"new.txt"}`, session)
	e.do(http.MethodPost, "/api/files/save", `{"path":"/notes.md","content":"changed"}`, session)
	e.do(http.MethodPost, "/api/files/rename", `{"from":"/new.txt","to":"/renamed.txt"}`, session)
	e.do(http.MethodPost, "/api/files/delete", `{"paths":["/renamed.txt"]}`, session)

	records := events(t, path)
	for _, name := range []string{
		logger.EventFileCreated, logger.EventFileSaved,
		logger.EventFileRenamed, logger.EventFileDeleted,
	} {
		record := findEvent(records, name)
		if record == nil {
			t.Errorf("%s was not logged", name)
			continue
		}
		if record["user"] != "writer" {
			t.Errorf("%s: user = %v", name, record["user"])
		}
	}
}

func TestLogsPasswordChange(t *testing.T) {
	e, path := logEnv(t)
	e.addUser("user1", "pw", "/alice", auth.RoleUser, auth.PermRead)
	session := e.login("user1", "pw")

	// A wrong current password is the interesting case: it is what an attacker
	// holding a stolen session would produce.
	e.do(http.MethodPost, "/api/auth/password",
		`{"current_password":"nope","new_password":"newpw123456"}`, session)
	record := findEvent(events(t, path), logger.EventPasswordChanged)
	if record == nil {
		t.Fatal("refused password change was not logged")
	}
}

func TestLogEventHandlerFieldsWinOverRequestFields(t *testing.T) {
	e, path := logEnv(t)
	r := httptest.NewRequest(http.MethodPost, "/api/shares", nil)
	r.RemoteAddr = "127.0.0.1:12345"

	e.srv.logEvent(r, &auth.User{Username: "alice"}, "test.event", "message", logger.Fields{
		"path": "/alice/docs/report.txt",
		"ip":   "handler-ip",
	})

	record := findEvent(events(t, path), "test.event")
	if record == nil {
		t.Fatal("test event was not logged")
	}
	if record["path"] != "/alice/docs/report.txt" {
		t.Errorf("path = %v, want the handler's target, not the request path", record["path"])
	}
	if record["ip"] != "handler-ip" {
		t.Errorf("ip = %v, want the handler field to win", record["ip"])
	}
	if record["method"] != http.MethodPost {
		t.Errorf("method = %v, want request context preserved", record["method"])
	}
	if record["user"] != "alice" {
		t.Errorf("user = %v, want alice", record["user"])
	}
}

func TestLogsCSRFFailure(t *testing.T) {
	e, path := logEnv(t)
	session := e.login("admin", "admin123")

	// Turn CSRF on: the environment leaves it off for simpler tests.
	if err := e.srv.Config.Update(func(c *config.Config) error {
		c.Security.CSRFProtection = true
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// A state-changing request carrying the session but no CSRF header must
	// be refused and logged.
	r := httptest.NewRequest(http.MethodPost, "/api/files/delete",
		strings.NewReader(`{"paths":["/top.txt"]}`))
	r.RemoteAddr = "127.0.0.1:12345"
	r.AddCookie(&http.Cookie{Name: security.CookieName, Value: session})
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, r)

	if rec.Code != http.StatusForbidden {
		t.Fatalf("status %d, want 403", rec.Code)
	}
	if findEvent(events(t, path), logger.EventCSRFFailed) == nil {
		t.Fatal("CSRF failure was not logged")
	}
}
