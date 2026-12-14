// Package share creates and verifies zero-state share links.
//
// A link carries everything needed to serve it inside an encrypted token:
// there is no shares file, no record and nothing to clean up. The token is
// AES-256-GCM sealed with a dedicated key, so its contents — the storage path,
// the owner's login name — are not readable from the URL, browser history or
// proxy logs, and any change to it is detected.
//
// The key is the only state. Rotating it invalidates every link at once, which
// is the revocation mechanism this model offers. Expiry is carried in each
// token as an absolute time, fixed when the link was created.
package share

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path"
	"strings"
	"time"
)

// Prefix is the first segment of every token. It lets a future format be
// introduced without guessing at the shape of an old one.
const Prefix = "v1"

// aadVersion binds a ciphertext to this format. A token sealed for a later,
// different payload cannot be opened as this one even under the same key.
const aadVersion = "filegator-share-v1"

// KeyBytes is the exact key size AES-256 accepts. A longer key is refused
// rather than truncated: a 64-byte hand-edited value should be corrected, not
// silently reduced to its first half.
const KeyBytes = 32

// nonceBytes matches GCM's standard nonce size. A fresh random nonce is used
// for every token; at 96 bits the chance of a collision is negligible for the
// number of links a file manager can create.
const nonceBytes = 12

// Share kinds. Folder links are reserved for a later release; the kind is in
// the token so adding them does not change the format.
const (
	KindFile   = "file"
	KindFolder = "folder"
)

// payload field limits. They keep a hand-built token from producing an
// enormous URL or an absurd log line, and they bound what a display name can
// carry onto the landing page.
const (
	maxPathBytes  = 4096
	maxNameBytes  = 256
	maxOwnerBytes = 256
	maxIDBytes    = 64
	maxKindBytes  = 16
)

// Errors returned by this package. ErrInvalid covers every untrustworthy
// token — malformed, tampered with, sealed by another key — so a caller cannot
// tell an unknown link from a forged one. ErrExpired and ErrWrongBackend are
// reported separately because a token that authenticates may honestly say why
// it is unusable.
var (
	ErrInvalid      = errors.New("share: invalid token")
	ErrExpired      = errors.New("share: link expired")
	ErrWrongBackend = errors.New("share: link belongs to another storage backend")
	ErrInvalidKey   = errors.New("share: key must be exactly 32 bytes")
)

// Spec describes a link to issue.
type Spec struct {
	// Kind is KindFile or KindFolder.
	Kind string
	// Path is the storage-root-relative path, always starting with "/".
	Path string
	// Backend is BackendFingerprint of the active storage description.
	Backend string
	// Owner is the login name, kept for logs and admin inspection. The
	// landing page never shows it.
	Owner string
	// OwnerName is the display name shown to the recipient. It is a snapshot
	// of the account at creation time.
	OwnerName string
	// Lifetime is how long the link stays valid. It must be at least a
	// second, because expiry is stored in whole seconds.
	Lifetime time.Duration
}

// Grant is the verified content of a token.
type Grant struct {
	// ID identifies this link in logs. It is not a credential.
	ID string
	// Kind is KindFile or KindFolder.
	Kind string
	// Path is the storage-root-relative path.
	Path string
	// Backend is the fingerprint of the storage that issued it.
	Backend string
	// Issued is when the link was created, in UTC.
	Issued time.Time
	// Expires is when it stops working, in UTC.
	Expires time.Time
	// Owner is the login name that created it.
	Owner string
	// OwnerName is the display name captured at creation.
	OwnerName string
}

// FileName returns the base name of the shared entry. The landing page shows
// this and never the full path, which would reveal the folder layout.
func (g *Grant) FileName() string {
	if g == nil {
		return ""
	}
	return path.Base(g.Path)
}

// Manager issues and opens tokens with one key.
type Manager struct {
	key []byte
	// now is overridable in tests.
	now func() time.Time
}

// NewManager returns a manager for the given key.
func NewManager(key []byte) (*Manager, error) {
	if len(key) != KeyBytes {
		return nil, ErrInvalidKey
	}
	// Copy so a caller cannot change the key after construction.
	copied := make([]byte, len(key))
	copy(copied, key)
	return &Manager{key: copied, now: time.Now}, nil
}

// Issue creates a token for spec and returns it together with the grant it
// represents, so the caller can log the link id without opening its own token.
func (m *Manager) Issue(spec Spec) (string, Grant, error) {
	if err := validateSpec(spec); err != nil {
		return "", Grant{}, err
	}

	issued := m.now().UTC().Truncate(time.Second)
	id, err := randomID()
	if err != nil {
		return "", Grant{}, err
	}
	expires := issued.Add(spec.Lifetime)

	p := payload{
		Version:   1,
		ID:        id,
		Kind:      spec.Kind,
		Path:      spec.Path,
		Backend:   spec.Backend,
		Issued:    issued.Unix(),
		Expires:   expires.Unix(),
		Owner:     spec.Owner,
		OwnerName: spec.OwnerName,
	}
	plain, err := json.Marshal(p)
	if err != nil {
		return "", Grant{}, err
	}

	gcm, err := m.aead()
	if err != nil {
		return "", Grant{}, err
	}
	nonce := make([]byte, nonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return "", Grant{}, err
	}
	sealed := gcm.Seal(nil, nonce, plain, []byte(aadVersion))

	raw := make([]byte, 0, len(nonce)+len(sealed))
	raw = append(raw, nonce...)
	raw = append(raw, sealed...)
	token := Prefix + "." + base64.RawURLEncoding.EncodeToString(raw)

	return token, Grant{
		ID:        id,
		Kind:      spec.Kind,
		Path:      spec.Path,
		Backend:   spec.Backend,
		Issued:    issued,
		Expires:   expires,
		Owner:     spec.Owner,
		OwnerName: spec.OwnerName,
	}, nil
}

// Open verifies a token and returns its grant.
//
// backend is BackendFingerprint of the storage currently configured. A token
// issued for another backend is refused instead of resolving a same-named path
// in a store it was never meant for.
func (m *Manager) Open(token, backend string) (*Grant, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 2 || parts[0] != Prefix || parts[1] == "" {
		return nil, ErrInvalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, ErrInvalid
	}

	gcm, err := m.aead()
	if err != nil {
		return nil, err
	}
	if len(raw) < nonceBytes+gcm.Overhead() {
		return nil, ErrInvalid
	}
	plain, err := gcm.Open(nil, raw[:nonceBytes], raw[nonceBytes:], []byte(aadVersion))
	if err != nil {
		return nil, ErrInvalid
	}

	var p payload
	if err := json.Unmarshal(plain, &p); err != nil {
		return nil, ErrInvalid
	}
	if p.Version != 1 || p.ID == "" || p.Backend == "" {
		return nil, ErrInvalid
	}
	if p.Kind != KindFile && p.Kind != KindFolder {
		return nil, ErrInvalid
	}
	if !validPath(p.Path) {
		return nil, ErrInvalid
	}
	if p.Expires <= 0 || p.Issued <= 0 {
		return nil, ErrInvalid
	}
	// A token for another store is not merely unusable, it is not meant for
	// this installation's contents; the caller reports it like an unknown link.
	if p.Backend != backend {
		return nil, ErrWrongBackend
	}
	if !m.now().Before(time.Unix(p.Expires, 0)) {
		return nil, ErrExpired
	}

	return &Grant{
		ID:        p.ID,
		Kind:      p.Kind,
		Path:      p.Path,
		Backend:   p.Backend,
		Issued:    time.Unix(p.Issued, 0).UTC(),
		Expires:   time.Unix(p.Expires, 0).UTC(),
		Owner:     p.Owner,
		OwnerName: p.OwnerName,
	}, nil
}

// payload is the encrypted content of a token. Field names are short to keep
// the URL reasonable; the encryption makes the length the only visible part.
type payload struct {
	Version   int    `json:"v"`
	ID        string `json:"id"`
	Kind      string `json:"k"`
	Path      string `json:"p"`
	Backend   string `json:"b"`
	Issued    int64  `json:"iat"`
	Expires   int64  `json:"exp"`
	Owner     string `json:"by,omitempty"`
	OwnerName string `json:"name,omitempty"`
}

func (m *Manager) aead() (cipher.AEAD, error) {
	block, err := aes.NewCipher(m.key)
	if err != nil {
		return nil, ErrInvalidKey
	}
	return cipher.NewGCM(block)
}

func validateSpec(spec Spec) error {
	if spec.Kind != KindFile && spec.Kind != KindFolder {
		return ErrInvalid
	}
	if !validPath(spec.Path) {
		return ErrInvalid
	}
	if spec.Backend == "" || len(spec.Backend) > maxIDBytes {
		return ErrInvalid
	}
	if len(spec.Owner) > maxOwnerBytes || len(spec.OwnerName) > maxNameBytes {
		return ErrInvalid
	}
	// Whole seconds are what the token stores, so anything shorter would be
	// expired the moment it was issued.
	if spec.Lifetime < time.Second {
		return ErrInvalid
	}
	return nil
}

// validPath enforces the shape the storage layer needs: absolute, non-empty,
// no NUL, and no segment that could climb. The API builds the path itself, but
// validating here means a caller cannot seal something the opener would later
// have to second-guess.
func validPath(p string) bool {
	if p == "" || len(p) > maxPathBytes || !strings.HasPrefix(p, "/") {
		return false
	}
	if strings.ContainsRune(p, 0) {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." {
			return false
		}
	}
	if path.Clean(p) != p {
		return false
	}
	return true
}

func randomID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// BackendFingerprint identifies a storage backend without carrying its
// description — which can be a long path — inside every token. Sixteen hex
// characters are enough to notice a change; the value is not a secret.
func BackendFingerprint(description string) string {
	sum := sha256.Sum256([]byte(description))
	return hex.EncodeToString(sum[:8])
}

// KeyFingerprint is what the admin interface shows instead of the key. Four
// bytes identify a key among rotations without revealing anything usable.
func KeyFingerprint(key []byte) string {
	sum := sha256.Sum256(key)
	return hex.EncodeToString(sum[:4])
}
