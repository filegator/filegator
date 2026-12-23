package app

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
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

func TestSystemdFDCount(t *testing.T) {
	cases := []struct {
		name    string
		pidEnv  string
		fdsEnv  string
		pid     int
		want    int
		active  bool
		wantErr bool
	}{
		{"matching", "100", "1", 100, 1, true, false},
		{"mismatched pid", "99", "2", 100, 0, false, false},
		{"missing pid", "", "2", 100, 0, false, false},
		{"missing fds", "100", "", 100, 0, false, false},
		{"zero fds", "100", "0", 100, 0, false, false},
		{"negative fds", "100", "-1", 100, 0, true, true},
		{"malformed fds", "100", "two", 100, 0, true, true},
		{"too many", "100", "10000", 100, 0, true, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, active, err := systemdFDCount(tc.pidEnv, tc.fdsEnv, tc.pid)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if got != tc.want || active != tc.active {
				t.Errorf("got %d/%v, want %d/%v", got, active, tc.want, tc.active)
			}
		})
	}
}

// TestSystemdInheritedListener spawns the test binary with one socket
// descriptor as file descriptor 3, the way systemd passes it.
func TestSystemdInheritedListener(t *testing.T) {
	if os.Getenv("FILEGATOR_SYSTEMD_HELPER") == "1" {
		os.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
		listener, active, err := systemdListener()
		if err != nil {
			t.Fatalf("systemdListener: %v", err)
		}
		if !active || listener == nil {
			t.Fatalf("active=%v listener=%v, want true/non-nil", active, listener)
		}
		_, pidSet := os.LookupEnv("LISTEN_PID")
		_, fdsSet := os.LookupEnv("LISTEN_FDS")
		_, namesSet := os.LookupEnv("LISTEN_FDNAMES")
		fmt.Fprintf(os.Stdout, "INHERITED %s CLEARED=%v\n",
			listener.Addr(), !pidSet && !fdsSet && !namesSet)
		listener.Close()
		return
	}

	dir := t.TempDir()
	sock := filepath.Join(dir, "one.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	f, err := ln.(*net.UnixListener).File()
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	cmd := exec.Command(os.Args[0], "-test.run=^TestSystemdInheritedListener$")
	cmd.ExtraFiles = []*os.File{f}
	var env []string
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "LISTEN_") && !strings.HasPrefix(entry, "FILEGATOR_SYSTEMD_HELPER=") {
			env = append(env, entry)
		}
	}
	cmd.Env = append(env, "FILEGATOR_SYSTEMD_HELPER=1", "LISTEN_FDS=1", "LISTEN_FDNAMES=web")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("helper failed: %v\n%s", err, out)
	}
	output := string(out)
	for _, want := range []string{"INHERITED", sock, "CLEARED=true"} {
		if !strings.Contains(output, want) {
			t.Errorf("helper output missing %q: %s", want, output)
		}
	}
}

func TestSystemdRejectsMultipleListeners(t *testing.T) {
	t.Setenv("LISTEN_PID", strconv.Itoa(os.Getpid()))
	t.Setenv("LISTEN_FDS", "2")
	_, active, err := systemdListener()
	if !active || err == nil || !strings.Contains(err.Error(), "exactly one") {
		t.Fatalf("systemdListener with two fds = %v (active %v), want exactly-one error", err, active)
	}
}
