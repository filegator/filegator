package app

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/filegator/filegator/internal/config"
)

// firstStartStarterSample is a users.json template shaped like the shipped
// one, so a first start copies it instead of falling back to the built-in
// accounts.
const firstStartStarterSample = `{"1":{"username":"admin","name":"Admin","role":"admin","homedir":"/","permissions":"read|write","password":"$2y$10$Nu35w4pteLfc7BDCIkDPkecjw8wsH8Y2GMfIewUbXLT7zzW6WOxwq"}}`

// firstStart starts an application in a folder that has never run before: no
// configuration file, no users file, no storage folder.
//
// Building the stores writes a configuration file, so it is removed just
// before New() runs. That is exactly the state of a binary started in an empty
// directory.
func firstStart(t *testing.T, dir string, withSample bool) *App {
	t.Helper()
	if withSample {
		sample := filepath.Join(dir, "private", "users.json.sample")
		if err := os.MkdirAll(filepath.Dir(sample), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(sample, []byte(firstStartStarterSample), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	path := filepath.Join(dir, "config.json")
	store, err := config.Load(path)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if err := store.Update(func(c *config.Config) error {
		c.Storage.Root = filepath.Join(dir, "repository")
		c.Auth.UsersFile = filepath.Join(dir, "private", "users.json")
		return nil
	}); err != nil {
		t.Fatalf("config.Update: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove config: %v", err)
	}

	a, err := New(store, "")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { a.Close() })
	return a
}

// TestFirstStartWritesTheConfigOnTheFirstRun is the sequence an operator
// reported: start a binary in an empty folder, save a setting, restart. The
// first start used to be read-only ("cannot be saved") because private/ did not
// exist yet, and only the second start wrote config.json — because the users
// provider had created private/ in between.
func TestFirstStartWritesTheConfigOnTheFirstRun(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")

	a := firstStart(t, dir, true)
	if a.config.ReadOnly() {
		t.Fatalf("the first start is read-only: %s", a.config.Why())
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("config.json should exist after the first start: %v", err)
	}
	a.Close()

	// Saving a setting works without a restart, and survives one.
	if err := a.config.Update(func(c *config.Config) error {
		c.Frontend.AppName = "Renamed"
		return nil
	}); err != nil {
		t.Fatalf("saving on the first start: %v", err)
	}
	reloaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Get().Frontend.AppName; got != "Renamed" {
		t.Errorf("app name after reload = %q", got)
	}
}
