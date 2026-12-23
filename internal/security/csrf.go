package security

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// CSRF implements signed, session-bound double-submit-cookie protection.
//
// A random nonce is signed with the server key and the current session
// cookie value, stored in a non-HttpOnly cookie so the frontend can read it,
// and sent back in the CSRFHeader header on state-changing requests. No
// server-side state is needed: an attacker on a different origin can make the
// browser send the cookie but cannot read it to populate the header, and a
// token fixed from another session or arbitrary value is not accepted because
// its signature does not match.
type CSRF struct {
	// CookieName is the cookie holding the token.
	CookieName string
	// Header is the request header carrying the token.
	Header string
	// Secure marks cookies Secure; requires HTTPS.
	Secure bool
	// Path scopes the cookie to a mount point; empty means the whole site.
	Path string
	// key signs tokens. It is normally the session key, so tokens from another
	// installation or after a key rotation are rejected too.
	key []byte
}

// Default CSRF settings, matching the names used by v7's frontend.
const (
	CSRFCookieName = "filegator_csrf"
	CSRFHeader     = "X-CSRF-Token"
)

// ErrCSRF is returned when validation fails.
var ErrCSRF = errors.New("security: invalid csrf token")

// NewCSRF returns a CSRF protector with a fresh random signing key. The
// application should use NewCSRFWithKey with its session key so tokens survive
// a restart and agree across replicas sharing the same key.
func NewCSRF(secure bool) *CSRF {
	key, err := GenerateKey()
	if err != nil {
		panic("security: generate csrf key: " + err.Error())
	}
	return NewCSRFWithKey(secure, key)
}

// NewCSRFWithKey returns a CSRF protector whose tokens are signed with key.
func NewCSRFWithKey(secure bool, key []byte) *CSRF {
	copied := make([]byte, len(key))
	copy(copied, key)
	return &CSRF{CookieName: CSRFCookieName, Header: CSRFHeader, Secure: secure, key: copied}
}

// NewToken returns a random, URL-safe nonce.
func NewToken() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// IssueForSession returns a fresh signed token bound to the given session
// cookie value (empty for an anonymous visitor).
func (c *CSRF) IssueForSession(session string) (string, error) {
	nonce, err := NewToken()
	if err != nil {
		return "", err
	}
	return nonce + "." + hex.EncodeToString(c.mac(session, nonce)), nil
}

// Token returns the current token for r when it is valid for r's session, or
// issues a new one. The returned boolean reports whether the caller must set
// the cookie on the response.
func (c *CSRF) Token(r *http.Request) (token string, fresh bool, err error) {
	session := sessionCookieValue(r)
	if cookie, err := r.Cookie(c.CookieName); err == nil && cookie.Value != "" {
		if c.validToken(cookie.Value, session) {
			return cookie.Value, false, nil
		}
	}
	token, err = c.IssueForSession(session)
	if err != nil {
		return "", false, err
	}
	return token, true, nil
}

// Cookie builds the cookie that stores token on the client.
func (c *CSRF) Cookie(token string) *http.Cookie {
	path := c.Path
	if path == "" {
		path = "/"
	}
	return &http.Cookie{
		Name:     c.CookieName,
		Value:    token,
		Path:     path,
		HttpOnly: false, // must be readable by the frontend
		Secure:   c.Secure,
		SameSite: http.SameSiteLaxMode,
	}
}

// Clear returns a cookie that deletes the CSRF token.
func (c *CSRF) Clear() *http.Cookie {
	path := c.Path
	if path == "" {
		path = "/"
	}
	return &http.Cookie{
		Name:     c.CookieName,
		Value:    "",
		Path:     path,
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: false,
		Secure:   c.Secure,
		SameSite: http.SameSiteLaxMode,
	}
}

// Valid reports whether r carries a matching token in both the cookie and the
// header and whether the token is signed for r's current session.
func (c *CSRF) Valid(r *http.Request) error {
	cookie, err := r.Cookie(c.CookieName)
	if err != nil || cookie.Value == "" {
		return ErrCSRF
	}
	header := r.Header.Get(c.Header)
	if header == "" {
		return ErrCSRF
	}
	if subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(header)) != 1 {
		return ErrCSRF
	}
	if !c.validToken(header, sessionCookieValue(r)) {
		return ErrCSRF
	}
	return nil
}

// sessionCookieValue returns the raw session cookie value a CSRF token must be
// bound to, or "" when there is no session cookie.
func sessionCookieValue(r *http.Request) string {
	if cookie, err := r.Cookie(CookieName); err == nil {
		return cookie.Value
	}
	return ""
}

func (c *CSRF) mac(session, nonce string) []byte {
	m := hmac.New(sha256.New, c.key)
	m.Write([]byte("filegator-csrf-v1|"))
	m.Write([]byte(strconv.Itoa(len(session))))
	m.Write([]byte(":"))
	m.Write([]byte(session))
	m.Write([]byte("|"))
	m.Write([]byte(nonce))
	return m.Sum(nil)
}

func (c *CSRF) validToken(token, session string) bool {
	nonce, signature, ok := strings.Cut(token, ".")
	if !ok || nonce == "" || signature == "" {
		return false
	}
	got, err := hex.DecodeString(signature)
	if err != nil {
		return false
	}
	return subtle.ConstantTimeCompare(got, c.mac(session, nonce)) == 1
}
