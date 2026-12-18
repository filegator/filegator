package local

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/filegator/filegator/internal/storage"
)

func TestPermissionErrorsMapToPermissionSentinel(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("cannot test permission errors as root")
	}
	r := newRoot(t)
	writeFile(t, r.Dir(), "locked/secret.txt", "x")
	locked := filepath.Join(r.Dir(), "locked")
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	check := func(name string, err error) {
		t.Helper()
		if !errors.Is(err, storage.ErrPermission) {
			t.Errorf("%s: got %v, want storage.ErrPermission", name, err)
		}
	}

	_, err := r.ReadDir("/locked")
	check("ReadDir", err)
	_, err = r.Stat("/locked/secret.txt")
	check("Stat", err)
	_, err = r.Open("/locked/secret.txt")
	check("Open", err)
	_, err = r.Create("/locked/new.txt")
	check("Create", err)
	_, err = r.OpenWrite("/locked/secret.txt")
	check("OpenWrite", err)
	err = r.Mkdir("/locked/sub")
	check("Mkdir", err)
	err = r.Rename("/locked/secret.txt", "/moved.txt")
	check("Rename", err)
	err = r.Chmod("/locked/secret.txt", 0o600)
	check("Chmod", err)
	err = r.Remove("/locked")
	check("Remove", err)
}
