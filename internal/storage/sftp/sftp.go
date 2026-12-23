// Package sftp implements the storage.Storage interface over SFTP.
//
// It mirrors the local backend's semantics: paths are virtual and always start
// with "/", a Scope confines a user to a home folder, and errors map onto the
// shared storage sentinel errors so handlers behave identically.
//
// SFTP has no server-side copy, so Copy downloads to memory and writes back.
// That is correct but slow for large trees; it is the same limitation v7's
// Flysystem adapter had.
package sftp

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"sync"
	"time"

	pkgsftp "github.com/pkg/sftp"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"

	"github.com/filegator/filegator/internal/config"
	"github.com/filegator/filegator/internal/storage"
)

// copyBufferSize bounds how much of a file is held in memory during Copy.
const copyBufferSize = 4 << 20

// dialTimeoutDefault is used when the config does not set one.
const dialTimeoutDefault = 15

// Backend talks to a remote server over SFTP. It keeps the connection
// parameters so a lost SSH session can be re-established on the next
// operation instead of requiring a restart.
type Backend struct {
	root string
	// realRoot is the symlink-resolved form of root, used to keep a home
	// folder or a provisioned directory from resolving outside the configured
	// storage root.
	realRoot   string
	addr       string
	sshCfg     *ssh.ClientConfig
	remoteAddr string
	sshClient  *ssh.Client
	client     *pkgsftp.Client
	// done is closed by the watcher goroutine once client.Wait returns, so an
	// idle disconnect is noticed before the next request is sent.
	done   chan struct{}
	mu     sync.RWMutex
	closed bool
}

// New connects to the configured server and returns a Backend rooted at
// cfg.Root on the remote machine.
func New(cfg config.SFTP, root string) (*Backend, error) {
	if cfg.Host == "" || cfg.User == "" {
		return nil, errors.New("sftp: host and user are required")
	}
	port := cfg.Port
	if port == 0 {
		port = 22
	}
	timeout := time.Duration(cfg.Timeout) * time.Second
	if cfg.Timeout == 0 {
		timeout = dialTimeoutDefault * time.Second
	}

	auth, err := authMethods(cfg)
	if err != nil {
		return nil, err
	}
	hostKey, err := hostKeyCallback(cfg.KnownHosts, cfg.InsecureIgnoreHostKey)
	if err != nil {
		return nil, err
	}

	cleanRoot := path.Clean("/" + strings.Trim(root, "/"))
	b := &Backend{
		root: cleanRoot,
		addr: fmt.Sprintf("%s:%d", cfg.Host, port),
		sshCfg: &ssh.ClientConfig{
			User:            cfg.User,
			Auth:            auth,
			HostKeyCallback: hostKey,
			Timeout:         timeout,
		},
	}

	// Fail fast when the root is missing or unreadable, so startup reports a
	// clear error instead of every request failing later.
	if err := b.dial(); err != nil {
		return nil, err
	}
	// Resolve the configured root once, the way the local backend does. A
	// home folder or EnsureDir path that follows a symlink outside this
	// canonical root must be refused even though the webserver cannot create
	// symlinks itself; remote users and external tools can place them.
	realRoot, err := b.realPath(b.root)
	if err != nil {
		_ = b.Close()
		return nil, fmt.Errorf("sftp: resolve root %s: %w", b.root, err)
	}
	b.realRoot = realRoot
	return b, nil
}

// dialLocked opens a fresh SSH and SFTP session and verifies the root is
// readable. Callers must hold b.mu for writing.
func (b *Backend) dialLocked() error {
	sshClient, err := ssh.Dial("tcp", b.addr, b.sshCfg)
	if err != nil {
		return fmt.Errorf("sftp: connect to %s: %w", b.addr, err)
	}
	client, err := pkgsftp.NewClient(sshClient)
	if err != nil {
		sshClient.Close()
		return fmt.Errorf("sftp: start session: %w", err)
	}
	if _, err := client.Stat(b.root); err != nil {
		client.Close()
		sshClient.Close()
		return fmt.Errorf("sftp: cannot read %s: %w", b.root, err)
	}
	// Like the pkg/sftp reconnect example, watch the SFTP session so a drop
	// is noticed while idle and the SSH connection is closed promptly.
	done := make(chan struct{})
	go func() {
		_ = client.Wait()
		sshClient.Close()
		close(done)
	}()
	b.sshClient = sshClient
	b.client = client
	b.done = done
	b.remoteAddr = sshClient.RemoteAddr().String()
	return nil
}

// dial initialises the first connection.
func (b *Backend) dial() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.dialLocked()
}

// authMethods builds the SSH authentication methods from the configuration.
func authMethods(cfg config.SFTP) ([]ssh.AuthMethod, error) {
	var methods []ssh.AuthMethod
	if cfg.Password != "" {
		methods = append(methods, ssh.Password(cfg.Password))
	}
	if cfg.PrivateKey != "" {
		data, err := os.ReadFile(cfg.PrivateKey)
		if err != nil {
			return nil, fmt.Errorf("sftp: read private key: %w", err)
		}
		signer, err := ssh.ParsePrivateKey(data)
		if err != nil {
			return nil, fmt.Errorf("sftp: parse private key: %w", err)
		}
		methods = append(methods, ssh.PublicKeys(signer))
	}
	if len(methods) == 0 {
		return nil, errors.New("sftp: a password or private key is required")
	}
	return methods, nil
}

// hostKeyCallback returns a known_hosts check when a file is configured, an
// accept-any policy only when explicitly requested, and an error otherwise.
func hostKeyCallback(knownHostsPath string, insecure bool) (ssh.HostKeyCallback, error) {
	if knownHostsPath == "" {
		if insecure {
			return ssh.InsecureIgnoreHostKey(), nil
		}
		return nil, errors.New("sftp: known_hosts is required unless insecure_ignore_host_key is set")
	}
	callback, err := knownhosts.New(knownHostsPath)
	if err != nil {
		return nil, fmt.Errorf("sftp: read known_hosts: %w", err)
	}
	return callback, nil
}

// Close ends the connection.
func (b *Backend) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return nil
	}
	b.closed = true
	var err error
	done := b.done
	if b.client != nil {
		err = b.client.Close()
		b.client = nil
	}
	b.done = nil
	if b.sshClient != nil {
		b.sshClient.Close()
		b.sshClient = nil
	}
	if done != nil {
		<-done
	}
	return err
}

// Description identifies the remote store for the admin UI.
func (b *Backend) Description() string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return "sftp://" + b.remoteAddr + b.root
}

// Capabilities reports what an SFTP server supports. chmod works on Unix
// servers, and the host filesystem picker is meaningless for a remote store.
func (b *Backend) Capabilities() storage.Caps {
	return storage.Caps{Chmod: true, ServerBrowse: false}
}

// Scope returns a confined view rooted at home.
func (b *Backend) Scope(home string) (storage.FS, error) {
	clean, err := storage.CleanPath(home)
	if err != nil {
		return nil, err
	}
	abs := b.abs(clean)
	info, err := b.stat(abs)
	if err != nil {
		if isNotExist(err) {
			return nil, storage.ErrNotFound
		}
		return nil, err
	}
	if !info.IsDir() {
		return nil, storage.ErrNotDir
	}
	// Resolve the home once, so later checks compare against the place the
	// server actually reads, not a path that may itself be a link.
	real, err := b.realPath(abs)
	if err != nil {
		return nil, err
	}
	if !within(b.realRoot, real) {
		return nil, storage.ErrOutsideScope
	}
	return &Scope{backend: b, home: clean, realHome: real}, nil
}

// EnsureDir creates a directory and its parents on the remote server.
func (b *Backend) EnsureDir(p string) error {
	clean, err := storage.CleanPath(p)
	if err != nil {
		return err
	}
	abs := b.abs(clean)
	// Lstat, not Stat: a dangling symlink at the target must be refused rather
	// than followed by MkdirAll to create its target outside the root.
	if _, err := b.lstat(abs); err == nil {
		return storage.ErrExists
	}
	// Verify the deepest existing ancestor resolves inside the root before
	// creating anything, matching local.Root.EnsureDir.
	existing := path.Dir(abs)
	for {
		if _, err := b.lstat(existing); err == nil {
			break
		}
		parent := path.Dir(existing)
		if parent == existing {
			return storage.ErrNotFound
		}
		existing = parent
	}
	// Resolve relative to the cached root so only the part below the root is
	// walked; re-walking the root's own ancestors on every provisioning check
	// would add round-trips for no benefit.
	rel := existing
	if b.root != "/" {
		var ok bool
		rel, ok = strings.CutPrefix(existing, b.root)
		if !ok || (rel != "" && !strings.HasPrefix(rel, "/")) {
			return storage.ErrOutsideRoot
		}
	}
	real, err := b.realPathFrom(b.realRoot, strings.TrimPrefix(rel, "/"))
	if err != nil {
		return err
	}
	if !within(b.realRoot, real) {
		return storage.ErrOutsideRoot
	}
	if err := b.mkdirAll(abs); err != nil {
		if isNotExist(err) {
			return storage.ErrNotFound
		}
		return err
	}
	return nil
}

// abs joins a cleaned virtual path onto the remote root.
func (b *Backend) abs(clean string) string {
	if clean == "/" {
		return b.root
	}
	return path.Join(b.root, strings.TrimPrefix(clean, "/"))
}

// Scope is a confined view of a remote directory.
type Scope struct {
	backend *Backend
	home    string
	// realHome is the symlink-resolved form of the home folder, used to stop
	// a link inside the home from reaching outside it.
	realHome string
}

// Home returns the home folder path relative to the storage root.
func (s *Scope) Home() string { return s.home }

// abs resolves a virtual path within the scope.
//
// Paths are interpreted relative to the scope home, exactly like the local
// backend: a scope at /team/alice sees its own files at "/", and ".." cannot
// climb above it.
func (s *Scope) abs(p string) (string, error) {
	clean, err := storage.CleanPath(p)
	if err != nil {
		return "", err
	}
	// Rebasing keeps the two backends consistent: "/" means the home folder.
	full := clean
	if s.home != "/" {
		full = path.Join(s.home, strings.TrimPrefix(clean, "/"))
		if !within(s.home, full) {
			return "", storage.ErrOutsideScope
		}
	}
	return s.backend.abs(full), nil
}

// Stat describes a path.
func (s *Scope) Stat(p string) (*storage.Entry, error) {
	clean, abs, err := s.resolve(p)
	if err != nil {
		return nil, err
	}
	info, err := s.backend.stat(abs)
	if err != nil {
		return nil, mapErr(err)
	}
	return toEntry(clean, info), nil
}

// ReadDir lists a directory.
func (s *Scope) ReadDir(dir string) ([]*storage.Entry, error) {
	clean, abs, err := s.resolve(dir)
	if err != nil {
		return nil, err
	}
	items, err := s.backend.readDir(abs)
	if err != nil {
		return nil, mapErr(err)
	}
	entries := make([]*storage.Entry, 0, len(items))
	for _, item := range items {
		entries = append(entries, toEntry(joinVirtual(clean, item.Name()), item))
	}
	sortEntries(entries)
	return entries, nil
}

// Open opens a remote file for reading.
func (s *Scope) Open(p string) (io.ReadCloser, error) {
	_, abs, err := s.resolve(p)
	if err != nil {
		return nil, err
	}
	f, err := s.backend.open(abs)
	if err != nil {
		return nil, mapErr(err)
	}
	return f, nil
}

// Create creates a new remote file, failing when it already exists.
func (s *Scope) Create(p string) (io.WriteCloser, error) {
	_, abs, err := s.resolve(p)
	if err != nil {
		return nil, err
	}
	// sftp has no exclusive-create flag, so check first. A racing writer can
	// still slip in between; the SFTP server would then get two handles on
	// the same file rather than losing data silently to a truncated one.
	if _, err := s.backend.stat(abs); err == nil {
		return nil, storage.ErrExists
	}
	f, err := s.backend.create(abs)
	if err != nil {
		return nil, mapErr(err)
	}
	return f, nil
}

// OpenWrite truncates an existing remote file for rewriting.
func (s *Scope) OpenWrite(p string) (io.WriteCloser, error) {
	_, abs, err := s.resolve(p)
	if err != nil {
		return nil, err
	}
	if _, err := s.backend.stat(abs); err != nil {
		return nil, mapErr(err)
	}
	f, err := s.backend.create(abs)
	if err != nil {
		return nil, mapErr(err)
	}
	return f, nil
}

// Mkdir creates one directory.
func (s *Scope) Mkdir(p string) error {
	_, abs, err := s.resolve(p)
	if err != nil {
		return err
	}
	if _, statErr := s.backend.stat(abs); statErr == nil {
		return storage.ErrExists
	}
	if err := s.backend.mkdir(abs); err != nil {
		return mapErr(err)
	}
	return nil
}

// MkdirAll creates a directory and its parents.
func (s *Scope) MkdirAll(p string) error {
	_, abs, err := s.resolve(p)
	if err != nil {
		return err
	}
	if err := s.backend.mkdirAll(abs); err != nil {
		return mapErr(err)
	}
	return nil
}

// Rename moves a file or directory.
func (s *Scope) Rename(src, dst string) error {
	_, absSrc, err := s.resolve(src)
	if err != nil {
		return err
	}
	_, absDst, err := s.resolve(dst)
	if err != nil {
		return err
	}
	if _, statErr := s.backend.stat(absDst); statErr == nil {
		return storage.ErrExists
	}
	if err := s.backend.rename(absSrc, absDst); err != nil {
		return mapErr(err)
	}
	return nil
}

// Copy copies a file or directory. SFTP has no server-side copy, so this
// streams the data through the client.
func (s *Scope) Copy(src, dst string) error {
	_, absSrc, err := s.resolve(src)
	if err != nil {
		return err
	}
	_, absDst, err := s.resolve(dst)
	if err != nil {
		return err
	}
	if _, statErr := s.backend.stat(absDst); statErr == nil {
		return storage.ErrExists
	}
	if within(absSrc, absDst) {
		return storage.ErrInvalidPath
	}
	return s.copyTree(absSrc, absDst)
}

// copyTree copies a file or directory recursively.
func (s *Scope) copyTree(src, dst string) error {
	// Every entry is checked, not only the top-level source: Stat and Open
	// follow a link inside the tree, which would otherwise copy its target
	// into the home. The destination is built under the validated root, so
	// only the source needs the check.
	if err := s.checkAbs(src); err != nil {
		return err
	}
	info, err := s.backend.stat(src)
	if err != nil {
		return mapErr(err)
	}
	if !info.IsDir() {
		return s.copyFile(src, dst)
	}
	if err := s.backend.mkdir(dst); err != nil && !isNotExist(err) {
		return mapErr(err)
	}
	items, err := s.backend.readDir(src)
	if err != nil {
		return mapErr(err)
	}
	for _, item := range items {
		if err := s.copyTree(path.Join(src, item.Name()), path.Join(dst, item.Name())); err != nil {
			return err
		}
	}
	return nil
}

// copyFile streams one file, holding at most copyBufferSize in memory.
func (s *Scope) copyFile(src, dst string) error {
	in, err := s.backend.open(src)
	if err != nil {
		return mapErr(err)
	}
	defer in.Close()

	out, err := s.backend.create(dst)
	if err != nil {
		return mapErr(err)
	}
	if _, err := io.CopyBuffer(out, in, make([]byte, copyBufferSize)); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// Remove deletes a file or directory tree.
func (s *Scope) Remove(p string) error {
	clean, abs, err := s.resolve(p)
	if err != nil {
		return err
	}
	if clean == "/" {
		return storage.ErrOutsideScope
	}
	if err := s.backend.removeAll(abs); err != nil {
		return mapErr(err)
	}
	return nil
}

// Chmod sets permission bits. Many SFTP servers ignore or reject this.
func (s *Scope) Chmod(p string, mode fs.FileMode) error {
	clean, abs, err := s.resolve(p)
	if err != nil {
		return err
	}
	if clean == "/" {
		return storage.ErrOutsideScope
	}
	if err := s.backend.chmod(abs, mode.Perm()); err != nil {
		return mapErr(err)
	}
	return nil
}

// Exists reports whether a path exists.
func (s *Scope) Exists(p string) bool {
	_, err := s.Stat(p)
	return err == nil
}

// checkAbs verifies that the absolute remote path abs stays inside the home
// after its symlinks are followed. abs must be under the home already;
// copyTree builds its children that way.
func (s *Scope) checkAbs(abs string) error {
	home := s.backend.abs(s.home)
	rel, ok := strings.CutPrefix(abs, home)
	if !ok || (rel != "" && !strings.HasPrefix(rel, "/")) {
		return storage.ErrOutsideScope
	}
	real, err := s.backend.realPathFrom(s.realHome, strings.TrimPrefix(rel, "/"))
	if err != nil {
		return err
	}
	if !within(s.realHome, real) {
		return storage.ErrOutsideScope
	}
	return nil
}

// resolve returns the cleaned virtual path and the absolute remote path.
//
// The path is checked twice: lexically against the home, and again after
// following every symlink the server would follow. The SFTP server resolves
// links on its own, so the second check is what keeps a link in the home from
// reaching another user's folder.
func (s *Scope) resolve(p string) (string, string, error) {
	clean, err := storage.CleanPath(p)
	if err != nil {
		return "", "", err
	}
	abs, err := s.abs(clean)
	if err != nil {
		return "", "", err
	}
	real, err := s.backend.realPathFrom(s.realHome, strings.TrimPrefix(clean, "/"))
	if err != nil {
		return "", "", err
	}
	if !within(s.realHome, real) {
		return "", "", storage.ErrOutsideScope
	}
	return clean, abs, nil
}
