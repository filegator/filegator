package app

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUnixSocketServesHTTP(t *testing.T) {
	a := newTestApp(t)
	sock := filepath.Join(t.TempDir(), "filegator.sock")

	ln, path, err := listen("unix:" + sock)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	if path != sock {
		t.Fatalf("unix path = %q, want %q", path, sock)
	}
	info, err := os.Stat(sock)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o660 {
		t.Errorf("socket mode = %o, want 660", mode)
	}

	srv := &http.Server{Handler: a}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	t.Cleanup(func() {
		srv.Close()
		<-done
	})

	client := &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	resp, err := client.Get("http://unix/api/ping")
	if err != nil {
		t.Fatalf("GET over unix socket: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"ok"`) {
		t.Fatalf("response = %d %s", resp.StatusCode, body)
	}
}

func TestUnixSocketReplacesStaleSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "stale.sock")
	old, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	old.(*net.UnixListener).SetUnlinkOnClose(false)
	old.Close()
	if _, err := os.Stat(sock); err != nil {
		t.Fatalf("precondition: stale socket missing: %v", err)
	}

	ln, _, err := listen("unix:" + sock)
	if err != nil {
		t.Fatalf("listen over stale socket: %v", err)
	}
	ln.Close()
}

func TestUnixSocketRefusesLiveSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "live.sock")
	live, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer live.Close()

	if _, _, err := listen("unix:" + sock); err == nil || !strings.Contains(err.Error(), "already in use") {
		t.Fatalf("listen over live socket = %v, want already in use", err)
	}
}

func TestUnixSocketRefusesNonSocketFile(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(sock, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := listen("unix:" + sock); err == nil || !strings.Contains(err.Error(), "not a socket") {
		t.Fatalf("listen over regular file = %v, want not a socket", err)
	}
	if data, err := os.ReadFile(sock); err != nil || string(data) != "keep" {
		t.Fatalf("regular file was modified: %q, %v", data, err)
	}
}

func TestUnixSocketRequiresPath(t *testing.T) {
	if _, _, err := listen("unix:"); err == nil {
		t.Fatal("empty unix socket path accepted")
	}
}

func TestTCPListenerStillWorks(t *testing.T) {
	ln, unixPath, err := listen("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	if unixPath != "" {
		t.Errorf("unixPath = %q for TCP listener", unixPath)
	}
	conn, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second)
	if err != nil {
		t.Fatalf("dial TCP listener: %v", err)
	}
	conn.Close()
}
