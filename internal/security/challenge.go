package security

import (
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"strings"
	"time"
)

// Challenge is a short-lived, signed token that carries a login between the
// password step and the second factor. It is not a session: it grants no
// access, is never set as a cookie, and expires on its own. No server state is
// needed because the TOTP step replay guard, not the token, makes a code
// single-use.
type Challenge struct {
	Username    string
	Fingerprint string
	Expires     time.Time
}

// IssueChallenge signs a second-factor challenge for an account whose password
// has just been accepted. fingerprint binds it to the account record, so a
// password change or revoked MFA invalidates an outstanding challenge.
func (s *Sessions) IssueChallenge(username, fingerprint string, ttl time.Duration) string {
	payload := fmt.Sprintf("c1|%s|%s|%d",
		b64(username), b64(fingerprint), time.Now().Add(ttl).UTC().Unix())
	return payload + "|" + s.mac("challenge|"+payload)
}

// VerifyChallenge checks a token from IssueChallenge and returns its contents.
// The token is bound to the session key, so rotating that key invalidates
// every outstanding challenge.
func (s *Sessions) VerifyChallenge(token string) (*Challenge, error) {
	parts := strings.Split(token, "|")
	if len(parts) != 5 || parts[0] != "c1" {
		return nil, ErrMalformedCookie
	}
	payload := strings.Join(parts[:4], "|")
	gotSig, err := hex.DecodeString(parts[4])
	if err != nil {
		return nil, ErrMalformedCookie
	}
	wantSig, err := hex.DecodeString(s.mac("challenge|" + payload))
	if err != nil {
		return nil, ErrMalformedCookie
	}
	if subtle.ConstantTimeCompare(gotSig, wantSig) != 1 {
		return nil, ErrBadSignature
	}
	username, err := unb64(parts[1])
	if err != nil {
		return nil, ErrMalformedCookie
	}
	fingerprint, err := unb64(parts[2])
	if err != nil {
		return nil, ErrMalformedCookie
	}
	var unix int64
	if _, err := fmt.Sscanf(parts[3], "%d", &unix); err != nil {
		return nil, ErrMalformedCookie
	}
	expires := time.Unix(unix, 0).UTC()
	if time.Now().After(expires) {
		return nil, ErrSessionExpired
	}
	return &Challenge{Username: username, Fingerprint: fingerprint, Expires: expires}, nil
}
