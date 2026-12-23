package sftp

import (
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	pkgsftp "github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"

	"github.com/filegator/filegator/internal/config"
	"github.com/filegator/filegator/internal/storage"
)

// testServer is an in-process SSH + SFTP server backed by a temporary
// directory, so the adapter is exercised over a real protocol connection.
type testServer struct {
	t        *testing.T
	listener net.Listener
	hostKey  ssh.Signer
	root     string
	done     chan struct{}

	mu    sync.Mutex
	conns map[ssh.Conn]struct{}
}

// startServer launches a server and returns it with its port.
func startServer(t *testing.T, root string) *testServer {
	t.Helper()

	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generate host key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		t.Fatalf("signer: %v", err)
	}

	srv := &testServer{t: t, hostKey: signer, root: root, done: make(chan struct{}), conns: make(map[ssh.Conn]struct{})}

	cfg := &ssh.ServerConfig{
		PasswordCallback: func(conn ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			if conn.User() == "demo" && string(pass) == "secret" {
				return nil, nil
			}
			return nil, errAuth
		},
	}
	cfg.AddHostKey(signer)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	srv.listener = listener

	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				close(srv.done)
				return
			}
			go srv.serve(conn, cfg)
		}
	}()

	t.Cleanup(func() {
		listener.Close()
		select {
		case <-srv.done:
		case <-time.After(2 * time.Second):
		}
	})
	return srv
}

// mustCreate creates an empty file, failing the test on error.
func mustCreate(t *testing.T, fsys storage.FS, path string) {
	t.Helper()
	w, err := fsys.Create(path)
	if err != nil {
		t.Fatalf("Create %s: %v", path, err)
	}
	if err := w.Close(); err != nil {
		t.Fatalf("Close %s: %v", path, err)
	}
}

// errAuth is returned when the password does not match.
var errAuth = &authError{}

type authError struct{}

func (e *authError) Error() string { return "authentication failed" }

// serve handshakes one connection and serves SFTP on it.
func (s *testServer) serve(conn net.Conn, cfg *ssh.ServerConfig) {
	sshConn, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		conn.Close()
		return
	}
	s.mu.Lock()
	s.conns[sshConn] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.conns, sshConn)
		s.mu.Unlock()
		sshConn.Close()
	}()
	go ssh.DiscardRequests(reqs)

	for newChan := range chans {
		if newChan.ChannelType() != "session" {
			newChan.Reject(ssh.UnknownChannelType, "only sessions")
			continue
		}
		channel, requests, err := newChan.Accept()
		if err != nil {
			continue
		}
		go func() {
			defer channel.Close()
			for req := range requests {
				if req.Type != "subsystem" || len(req.Payload) < 4 || string(req.Payload[4:]) != "sftp" {
					req.Reply(false, nil)
					continue
				}
				req.Reply(true, nil)
				// Serve with the server-side helper, rooted at the temp dir.
				server, err := pkgsftp.NewServer(channel, pkgsftp.WithServerWorkingDirectory(s.root))
				if err != nil {
					return
				}
				server.Serve()
				server.Close()
				return
			}
		}()
	}
}

// port returns the listening port.
func (s *testServer) port() int {
	return s.listener.Addr().(*net.TCPAddr).Port
}

// dropConnections closes every live server-side connection, simulating a
// network failure or server restart while keeping the listener up for the
// client's reconnect.
func (s *testServer) dropConnections() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for conn := range s.conns {
		conn.Close()
	}
}

// newTestBackend starts a server and connects the adapter to it.
func newTestBackend(t *testing.T) (*Backend, string) {
	t.Helper()
	root := t.TempDir()
	srv := startServer(t, root)

	// The in-process server serves the real filesystem, so the remote root is
	// the temporary directory itself rather than "/".
	backend, err := New(config.SFTP{
		Host:                  "127.0.0.1",
		Port:                  srv.port(),
		User:                  "demo",
		Password:              "secret",
		Timeout:               5,
		InsecureIgnoreHostKey: true,
	}, root)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { backend.Close() })
	return backend, root
}

func TestSFTPReconnectsAfterConnectionDrop(t *testing.T) {
	root := t.TempDir()
	srv := startServer(t, root)
	b, err := New(config.SFTP{
		Host:                  "127.0.0.1",
		Port:                  srv.port(),
		User:                  "demo",
		Password:              "secret",
		Timeout:               5,
		InsecureIgnoreHostKey: true,
	}, root)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	t.Cleanup(func() { b.Close() })
	fsys, err := b.Scope("/")
	if err != nil {
		t.Fatalf("Scope: %v", err)
	}
	mustCreate(t, fsys, "/before.txt")

	srv.dropConnections()

	// The first operation notices the dropped session and reconnects.
	entries, err := fsys.ReadDir("/")
	if err != nil {
		t.Fatalf("ReadDir after drop: %v", err)
	}
	if len(entries) != 1 || entries[0].Name != "before.txt" {
		t.Errorf("entries after reconnect = %+v", entries)
	}
	mustCreate(t, fsys, "/after.txt")
	if _, err := fsys.Stat("/after.txt"); err != nil {
		t.Errorf("Stat after reconnect: %v", err)
	}
}

func TestSFTPClosedBackendDoesNotReconnect(t *testing.T) {
	b, _ := newTestBackend(t)
	fsys, _ := b.Scope("/")
	if err := b.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := fsys.ReadDir("/"); err == nil {
		t.Error("a closed backend still answered a request")
	}
}

func TestSFTPReadWrite(t *testing.T) {
	b, _ := newTestBackend(t)
	fsys, err := b.Scope("/")
	if err != nil {
		t.Fatalf("Scope: %v", err)
	}

	if err := fsys.Mkdir("/docs"); err != nil {
		t.Fatalf("Mkdir: %v", err)
	}
	w, err := fsys.Create("/docs/a.txt")
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if _, err := w.Write([]byte("hello sftp")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}

	r, err := fsys.Open("/docs/a.txt")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "hello sftp" {
		t.Errorf("content = %q", data)
	}
}

func TestSFTPReadDirAndStat(t *testing.T) {
	b, _ := newTestBackend(t)
	fsys, _ := b.Scope("/")
	fsys.Mkdir("/dir")
	mustCreate(t, fsys, "/file.txt")

	entries, err := fsys.ReadDir("/")
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %+v", entries)
	}
	if !entries[0].IsDir || entries[0].Name != "dir" {
		t.Errorf("directories should sort first: %+v", entries)
	}

	entry, err := fsys.Stat("/file.txt")
	if err != nil {
		t.Fatal(err)
	}
	if entry.IsDir || entry.Path != "/file.txt" {
		t.Errorf("entry = %+v", entry)
	}
}

func TestSFTPRenameAndRemove(t *testing.T) {
	b, _ := newTestBackend(t)
	fsys, _ := b.Scope("/")
	mustCreate(t, fsys, "/a.txt")

	if err := fsys.Rename("/a.txt", "/b.txt"); err != nil {
		t.Fatalf("Rename: %v", err)
	}
	if !fsys.Exists("/b.txt") || fsys.Exists("/a.txt") {
		t.Error("rename did not take effect")
	}
	if err := fsys.Remove("/b.txt"); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if fsys.Exists("/b.txt") {
		t.Error("file still exists")
	}
}

func TestSFTPRenameRefusesOverwrite(t *testing.T) {
	b, _ := newTestBackend(t)
	fsys, _ := b.Scope("/")
	mustCreate(t, fsys, "/a.txt")
	mustCreate(t, fsys, "/b.txt")

	if err := fsys.Rename("/a.txt", "/b.txt"); err != storage.ErrExists {
		t.Fatalf("got %v, want ErrExists", err)
	}
}

func TestSFTPCopyFile(t *testing.T) {
	b, _ := newTestBackend(t)
	fsys, _ := b.Scope("/")
	w, _ := fsys.Create("/src.txt")
	w.Write([]byte("payload"))
	w.Close()

	if err := fsys.Copy("/src.txt", "/dst.txt"); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	r, err := fsys.Open("/dst.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	data, _ := io.ReadAll(r)
	if string(data) != "payload" {
		t.Errorf("content = %q", data)
	}
}

func TestSFTPCopyDirectory(t *testing.T) {
	b, _ := newTestBackend(t)
	fsys, _ := b.Scope("/")
	fsys.Mkdir("/src")
	w, _ := fsys.Create("/src/a.txt")
	w.Write([]byte("x"))
	w.Close()

	if err := fsys.Copy("/src", "/dst"); err != nil {
		t.Fatalf("Copy dir: %v", err)
	}
	if !fsys.Exists("/dst/a.txt") {
		t.Error("nested file not copied")
	}
}

func TestSFTPScopeConfinement(t *testing.T) {
	b, _ := newTestBackend(t)
	fsys, _ := b.Scope("/")
	fsys.MkdirAll("/team/alice")
	fsys.MkdirAll("/team/bob")
	mustCreate(t, fsys, "/team/bob/secret.txt")

	alice, err := b.Scope("/team/alice")
	if err != nil {
		t.Fatalf("Scope: %v", err)
	}

	if _, err := alice.Open("/../bob/secret.txt"); err == nil {
		t.Error("alice read bob's file")
	}
	if alice.Exists("/../bob/secret.txt") {
		t.Error("alice sees bob's file")
	}
	if _, err := alice.ReadDir("/.."); err == nil {
		t.Error("alice listed outside her home")
	}
	if err := alice.Remove("/../bob/secret.txt"); err == nil {
		t.Error("alice removed bob's file")
	}
}

// TestSFTPScopeSymlinkEscapeRejected mirrors the local backend's test: a link
// inside the home must not reach another folder through any operation.
func TestSFTPScopeSymlinkEscapeRejected(t *testing.T) {
	b, root := newTestBackend(t)
	aliceDir := filepath.Join(root, "alice")
	bobDir := filepath.Join(root, "bob")
	for _, dir := range []string{aliceDir, bobDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	secret := filepath.Join(bobDir, "secret.txt")
	if err := os.WriteFile(secret, []byte("bob private data"), 0o644); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	if err := os.Symlink(bobDir, filepath.Join(aliceDir, "abs")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink("../bob", filepath.Join(aliceDir, "rel")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	alice, err := b.Scope("/alice")
	if err != nil {
		t.Fatalf("Scope: %v", err)
	}

	for _, link := range []string{"/abs", "/rel"} {
		if _, err := alice.ReadDir(link); !errors.Is(err, storage.ErrOutsideScope) {
			t.Errorf("ReadDir(%s) err = %v, want ErrOutsideScope", link, err)
		}
		if _, err := alice.Open(link + "/secret.txt"); !errors.Is(err, storage.ErrOutsideScope) {
			t.Errorf("Open(%s) err = %v, want ErrOutsideScope", link, err)
		}
		if _, err := alice.OpenWrite(link + "/secret.txt"); !errors.Is(err, storage.ErrOutsideScope) {
			t.Errorf("OpenWrite(%s) err = %v, want ErrOutsideScope", link, err)
		}
		if _, err := alice.Create(link + "/new.txt"); !errors.Is(err, storage.ErrOutsideScope) {
			t.Errorf("Create(%s) err = %v, want ErrOutsideScope", link, err)
		}
		if err := alice.Remove(link + "/secret.txt"); !errors.Is(err, storage.ErrOutsideScope) {
			t.Errorf("Remove(%s) err = %v, want ErrOutsideScope", link, err)
		}
		if err := alice.Rename(link+"/secret.txt", "/stolen.txt"); !errors.Is(err, storage.ErrOutsideScope) {
			t.Errorf("Rename(%s) err = %v, want ErrOutsideScope", link, err)
		}
	}

	data, err := os.ReadFile(secret)
	if err != nil {
		t.Fatalf("read secret: %v", err)
	}
	if string(data) != "bob private data" {
		t.Errorf("bob's file changed to %q", data)
	}
	if _, err := os.Stat(filepath.Join(bobDir, "new.txt")); !os.IsNotExist(err) {
		t.Error("a file was created in bob's folder")
	}
}

// TestSFTPScopeSymlinkedHomeOutsideRootRejected covers a home folder that is
// itself a symlink pointing outside the configured storage root. Operations
// inside the home would otherwise be confined to the external target.
func TestSFTPScopeSymlinkedHomeOutsideRootRejected(t *testing.T) {
	b, root := newTestBackend(t)
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret.txt"), []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "alice")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	if _, err := b.Scope("/alice"); !errors.Is(err, storage.ErrOutsideScope) {
		t.Fatalf("Scope(symlinked home outside root) err = %v, want ErrOutsideScope", err)
	}
}

// TestSFTPEnsureDirRefusesSymlinkOutsideRoot keeps home provisioning from
// creating directories through an existing or dangling symlink outside the
// storage root.
func TestSFTPEnsureDirRefusesSymlinkOutsideRoot(t *testing.T) {
	b, root := newTestBackend(t)
	outside := t.TempDir()

	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := b.EnsureDir("/link/newdir"); !errors.Is(err, storage.ErrOutsideRoot) {
		t.Errorf("EnsureDir through symlink err = %v, want ErrOutsideRoot", err)
	}
	if _, err := os.Stat(filepath.Join(outside, "newdir")); !os.IsNotExist(err) {
		t.Error("EnsureDir created a directory outside the root through a symlink")
	}

	target := filepath.Join(outside, "created")
	if err := os.Symlink(target, filepath.Join(root, "dangling")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := b.EnsureDir("/dangling"); !errors.Is(err, storage.ErrExists) {
		t.Errorf("EnsureDir on dangling symlink err = %v, want ErrExists", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Error("EnsureDir followed a dangling symlink outside the root")
	}
}

// TestSFTPScopeSymlinkInsideHomeAllowed keeps the confinement from breaking
// links that point at another place inside the same home.
func TestSFTPScopeSymlinkInsideHomeAllowed(t *testing.T) {
	b, root := newTestBackend(t)
	aliceDir := filepath.Join(root, "alice")
	realDir := filepath.Join(aliceDir, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "f.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Symlink("real", filepath.Join(aliceDir, "rel")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(realDir, filepath.Join(aliceDir, "abs")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	alice, err := b.Scope("/alice")
	if err != nil {
		t.Fatalf("Scope: %v", err)
	}

	for _, link := range []string{"/rel", "/abs"} {
		if err := os.WriteFile(filepath.Join(realDir, "f.txt"), []byte("ok"), 0o644); err != nil {
			t.Fatalf("reset: %v", err)
		}
		entries, err := alice.ReadDir(link)
		if err != nil {
			t.Fatalf("ReadDir(%s): %v", link, err)
		}
		if len(entries) != 1 || entries[0].Name != "f.txt" {
			t.Errorf("ReadDir(%s) = %v", link, entries)
		}
		r, err := alice.Open(link + "/f.txt")
		if err != nil {
			t.Fatalf("Open(%s): %v", link, err)
		}
		data, err := io.ReadAll(r)
		r.Close()
		if err != nil || string(data) != "ok" {
			t.Errorf("read %s = %q, %v", link, data, err)
		}
		w, err := alice.OpenWrite(link + "/f.txt")
		if err != nil {
			t.Fatalf("OpenWrite(%s): %v", link, err)
		}
		if _, err := w.Write([]byte("changed")); err != nil {
			t.Fatalf("write %s: %v", link, err)
		}
		if err := w.Close(); err != nil {
			t.Fatalf("close %s: %v", link, err)
		}
	}
	data, err := os.ReadFile(filepath.Join(realDir, "f.txt"))
	if err != nil || string(data) != "changed" {
		t.Errorf("target file = %q, %v", data, err)
	}
}

// TestSFTPScopeSymlinkLoopRejected bounds a chain that never reaches a file.
func TestSFTPScopeSymlinkLoopRejected(t *testing.T) {
	b, root := newTestBackend(t)
	aliceDir := filepath.Join(root, "alice")
	if err := os.MkdirAll(aliceDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.Symlink("loop", filepath.Join(aliceDir, "loop")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	alice, err := b.Scope("/alice")
	if err != nil {
		t.Fatalf("Scope: %v", err)
	}
	if _, err := alice.Open("/loop"); !errors.Is(err, storage.ErrInvalidPath) {
		t.Errorf("Open(loop) err = %v, want ErrInvalidPath", err)
	}
}

func TestSFTPMissingRootFailsFast(t *testing.T) {
	root := t.TempDir()
	srv := startServer(t, root)

	if _, err := New(config.SFTP{
		Host:                  "127.0.0.1",
		Port:                  srv.port(),
		User:                  "demo",
		Password:              "secret",
		Timeout:               5,
		InsecureIgnoreHostKey: true,
	}, "/does-not-exist"); err == nil {
		t.Fatal("expected an error for a missing remote root")
	}
}

func TestSFTPAuthFailure(t *testing.T) {
	root := t.TempDir()
	srv := startServer(t, root)

	if _, err := New(config.SFTP{
		Host:                  "127.0.0.1",
		Port:                  srv.port(),
		User:                  "demo",
		Password:              "wrong",
		Timeout:               5,
		InsecureIgnoreHostKey: true,
	}, "/"); err == nil {
		t.Fatal("expected an authentication error")
	}
}

func TestSFTPEnsureDir(t *testing.T) {
	b, root := newTestBackend(t)

	if err := b.EnsureDir("/new/nested"); err != nil {
		t.Fatalf("EnsureDir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "new", "nested")); err != nil {
		t.Fatalf("directory not created on disk: %v", err)
	}
	if err := b.EnsureDir("/new/nested"); err != storage.ErrExists {
		t.Fatalf("got %v, want ErrExists", err)
	}
}

func TestSFTPCapabilities(t *testing.T) {
	b, _ := newTestBackend(t)
	caps := b.Capabilities()
	if !caps.Chmod {
		t.Error("sftp should support chmod")
	}
	if caps.ServerBrowse {
		t.Error("sftp must not offer the host filesystem picker")
	}
}

// TestSFTPScopeCopyNestedSymlinkEscapeRejected mirrors the local backend: a
// link inside a copied folder must not pull its target into the home.
func TestSFTPScopeCopyNestedSymlinkEscapeRejected(t *testing.T) {
	b, root := newTestBackend(t)
	aliceDir := filepath.Join(root, "alice")
	bobDir := filepath.Join(root, "bob")
	for _, dir := range []string{filepath.Join(aliceDir, "docs"), bobDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", dir, err)
		}
	}
	if err := os.WriteFile(filepath.Join(aliceDir, "docs", "note.txt"), []byte("mine"), 0o644); err != nil {
		t.Fatalf("write note: %v", err)
	}
	if err := os.WriteFile(filepath.Join(bobDir, "secret.txt"), []byte("bob secret"), 0o644); err != nil {
		t.Fatalf("write secret: %v", err)
	}
	if err := os.Symlink(filepath.Join(bobDir, "secret.txt"), filepath.Join(aliceDir, "docs", "file-link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := os.Symlink(bobDir, filepath.Join(aliceDir, "docs", "dir-link")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	alice, err := b.Scope("/alice")
	if err != nil {
		t.Fatalf("Scope: %v", err)
	}
	if err := alice.Copy("/docs", "/copies"); !errors.Is(err, storage.ErrOutsideScope) {
		t.Fatalf("Copy err = %v, want ErrOutsideScope", err)
	}
	if alice.Exists("/copies/docs/file-link") || alice.Exists("/copies/docs/dir-link/secret.txt") {
		t.Error("a linked target was copied into the home")
	}
}

// TestSFTPScopeCopyNestedSymlinkInsideHomeAllowed keeps the copy fix from
// breaking links that lead elsewhere inside the same home.
func TestSFTPScopeCopyNestedSymlinkInsideHomeAllowed(t *testing.T) {
	b, root := newTestBackend(t)
	aliceDir := filepath.Join(root, "alice")
	realDir := filepath.Join(aliceDir, "real")
	if err := os.MkdirAll(filepath.Join(aliceDir, "docs"), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "data.txt"), []byte("data"), 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Symlink(filepath.Join("..", "real", "data.txt"), filepath.Join(aliceDir, "docs", "alias.txt")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}

	alice, err := b.Scope("/alice")
	if err != nil {
		t.Fatalf("Scope: %v", err)
	}
	if err := alice.Copy("/docs", "/copies"); err != nil {
		t.Fatalf("Copy: %v", err)
	}
	r, err := alice.Open("/copies/alias.txt")
	if err != nil {
		t.Fatalf("Open copy: %v", err)
	}
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil || string(data) != "data" {
		t.Errorf("copied content = %q, %v", data, err)
	}
}
