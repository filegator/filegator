package sftp

import (
	"os"
	"path"
	"strings"

	"github.com/filegator/filegator/internal/storage"
)

// maxSymlinks bounds a chain of links, matching the usual kernel limit.
const maxSymlinks = 40

// realPath returns the canonical form of abs with every symlink resolved.
func (b *Backend) realPath(abs string) (string, error) {
	return b.realPathFrom("/", abs)
}

// realPathFrom resolves every symlink in rel, which is interpreted against the
// already-canonical base, and returns the resulting absolute remote path.
//
// The SFTP realpath request cannot be trusted for this: the protocol only asks
// the server to canonicalise, and servers differ on whether that follows
// symlinks (pkg/sftp's own server does not). Walking the components with LSTAT
// and READLINK asks for the one thing that matters — the target of each link —
// so the answer does not depend on the server's realpath policy. Starting at
// the home folder keeps the walk to the part below it, which is the only part
// that can send a request outside the home.
func (b *Backend) realPathFrom(base, rel string) (string, error) {
	resolved := path.Clean(base)
	pending := splitPath(rel)
	links := 0
	for len(pending) > 0 {
		comp := pending[0]
		pending = pending[1:]
		switch comp {
		case "", ".":
			continue
		case "..":
			resolved = path.Dir(resolved)
			continue
		}
		next := path.Join(resolved, comp)
		info, err := b.client.Lstat(next)
		if err != nil {
			if isNotExist(err) {
				// A missing component cannot be a link, and the names below
				// it are about to be created. Keep the lexical walk so
				// MkdirAll works; the operation itself reports a missing
				// parent when the caller needed one to exist.
				resolved = next
				continue
			}
			return "", mapErr(err)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			resolved = next
			continue
		}
		links++
		if links > maxSymlinks {
			return "", storage.ErrInvalidPath
		}
		target, err := b.client.ReadLink(next)
		if err != nil {
			return "", mapErr(err)
		}
		if path.IsAbs(target) {
			// An absolute target restarts at the remote root.
			resolved = "/"
		}
		pending = append(splitPath(target), pending...)
	}
	return path.Clean(resolved), nil
}

// splitPath splits a remote POSIX path into components, dropping the leading
// slash so an absolute target restarts the walk at "/".
func splitPath(p string) []string {
	return strings.Split(strings.TrimPrefix(p, "/"), "/")
}
