package sftp

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"

	pkgsftp "github.com/pkg/sftp"
)

// errBackendClosed reports use of a backend after Close.
var errBackendClosed = errors.New("sftp: storage backend is closed")

// isConnectionError reports whether err means the SSH/SFTP session itself was
// lost or closed, rather than the server answering a request. Only those
// failures justify re-dialling and retrying once; server errors such as
// permission denied or no such file must be returned as they are.
func isConnectionError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, pkgsftp.ErrSSHFxConnectionLost) || errors.Is(err, pkgsftp.ErrSSHFxNoConnection) {
		return true
	}
	var status *pkgsftp.StatusError
	if errors.As(err, &status) {
		return false
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, net.ErrClosed) || errors.Is(err, fs.ErrClosed) || errors.Is(err, os.ErrClosed) {
		return true
	}
	var netErr net.Error
	return errors.As(err, &netErr)
}

// reconnect replaces the broken connection (when failed matches the current
// client) with a fresh SSH/SFTP session. It is serialised so concurrent
// requests that notice the same failure only dial once.
func (b *Backend) reconnect(failed *pkgsftp.Client) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return errBackendClosed
	}
	if b.client != nil && b.client != failed {
		// Another request already re-established the connection.
		return nil
	}
	if b.client != nil {
		b.client.Close()
		b.client = nil
	}
	if b.sshClient != nil {
		b.sshClient.Close()
		b.sshClient = nil
	}
	return b.dialLocked()
}

// withClient runs fn with the live client, reconnecting and retrying once if
// the connection drops. The read lock keeps the client alive for the duration
// of one call; a reconnect swaps it under the write lock.
func (b *Backend) withClient(fn func(*pkgsftp.Client) error) error {
	retried := false
	for {
		b.mu.RLock()
		if b.closed {
			b.mu.RUnlock()
			return errBackendClosed
		}
		client := b.client
		if client == nil {
			b.mu.RUnlock()
			if err := b.reconnect(nil); err != nil {
				return err
			}
			continue
		}
		err := fn(client)
		b.mu.RUnlock()
		if err == nil {
			return nil
		}
		if !retried && isConnectionError(err) {
			retried = true
			if rerr := b.reconnect(client); rerr != nil {
				return fmt.Errorf("%w (reconnect failed: %v)", err, rerr)
			}
			continue
		}
		return err
	}
}

// Client operations wrapped through withClient. Each closure assigns its
// result only on success, so a retried operation cannot leak a partial value.

func (b *Backend) stat(p string) (os.FileInfo, error) {
	var info os.FileInfo
	err := b.withClient(func(c *pkgsftp.Client) error {
		var err error
		info, err = c.Stat(p)
		return err
	})
	return info, err
}

func (b *Backend) lstat(p string) (os.FileInfo, error) {
	var info os.FileInfo
	err := b.withClient(func(c *pkgsftp.Client) error {
		var err error
		info, err = c.Lstat(p)
		return err
	})
	return info, err
}

func (b *Backend) readLink(p string) (string, error) {
	var target string
	err := b.withClient(func(c *pkgsftp.Client) error {
		var err error
		target, err = c.ReadLink(p)
		return err
	})
	return target, err
}

func (b *Backend) readDir(p string) ([]os.FileInfo, error) {
	var entries []os.FileInfo
	err := b.withClient(func(c *pkgsftp.Client) error {
		var err error
		entries, err = c.ReadDir(p)
		return err
	})
	return entries, err
}

func (b *Backend) open(p string) (io.ReadCloser, error) {
	var f *pkgsftp.File
	err := b.withClient(func(c *pkgsftp.Client) error {
		var err error
		f, err = c.Open(p)
		return err
	})
	if err != nil {
		return nil, err
	}
	return f, nil
}

func (b *Backend) create(p string) (io.WriteCloser, error) {
	var f *pkgsftp.File
	err := b.withClient(func(c *pkgsftp.Client) error {
		var err error
		f, err = c.Create(p)
		return err
	})
	if err != nil {
		return nil, err
	}
	return f, nil
}

func (b *Backend) mkdir(p string) error {
	return b.withClient(func(c *pkgsftp.Client) error { return c.Mkdir(p) })
}

func (b *Backend) mkdirAll(p string) error {
	return b.withClient(func(c *pkgsftp.Client) error { return c.MkdirAll(p) })
}

func (b *Backend) rename(src, dst string) error {
	return b.withClient(func(c *pkgsftp.Client) error { return c.Rename(src, dst) })
}

func (b *Backend) removeAll(p string) error {
	return b.withClient(func(c *pkgsftp.Client) error { return c.RemoveAll(p) })
}

func (b *Backend) chmod(p string, mode os.FileMode) error {
	return b.withClient(func(c *pkgsftp.Client) error { return c.Chmod(p, mode) })
}
