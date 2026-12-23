// Package totp implements RFC 6238 time-based one-time passwords (TOTP) with
// the defaults authenticator apps expect: HMAC-SHA1, six digits, 30-second
// periods. It uses only the standard library, so FileGator needs no new
// dependency for two-factor authentication.
package totp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/base32"
	"encoding/binary"
	"fmt"
	"net/url"
	"strings"
	"time"
)

// Parameters of the codes this package issues. They are part of the otpauth
// URI so an authenticator app does not have to assume them.
const (
	Digits = 6
	Period = 30 * time.Second
	Issuer = "FileGator"
)

var base32Enc = base32.StdEncoding.WithPadding(base32.NoPadding)

// GenerateSecret returns a fresh 160-bit secret in base32, the usual strength
// for TOTP and what authenticator apps expect.
func GenerateSecret() (string, error) {
	raw := make([]byte, 20)
	if _, err := rand.Read(raw); err != nil {
		return "", fmt.Errorf("totp: generate secret: %w", err)
	}
	return base32Enc.EncodeToString(raw), nil
}

// decodeSecret accepts lowercase, spaces and padding so a secret copied by
// hand from users.json or a screen still verifies.
func decodeSecret(secret string) ([]byte, error) {
	clean := strings.ToUpper(strings.NewReplacer(" ", "", "-", "").Replace(strings.TrimSpace(secret)))
	clean = strings.TrimRight(clean, "=")
	key, err := base32Enc.DecodeString(clean)
	if err != nil {
		return nil, fmt.Errorf("totp: invalid secret: %w", err)
	}
	if len(key) == 0 {
		return nil, fmt.Errorf("totp: empty secret")
	}
	return key, nil
}

// counter returns the RFC 6238 time step for t.
func counter(t time.Time) int64 {
	return t.Unix() / int64(Period/time.Second)
}

// Code returns the six-digit code for secret at time t. It is exported for
// tests and for showing a current code; verification uses Validate.
func Code(secret string, t time.Time) (string, error) {
	key, err := decodeSecret(secret)
	if err != nil {
		return "", err
	}
	return codeForCounter(key, counter(t)), nil
}

func codeForCounter(key []byte, step int64) string {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	m := hmac.New(sha1.New, key)
	m.Write(msg[:])
	sum := m.Sum(nil)
	off := sum[len(sum)-1] & 0x0f
	value := binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
	mod := uint32(1)
	for i := 0; i < Digits; i++ {
		mod *= 10
	}
	return fmt.Sprintf("%0*d", Digits, value%mod)
}

// Validate checks code against secret at time t, accepting one step in either
// direction so a slightly skewed clock or a code entered at the edge of a
// period still works. It returns the matched counter so the caller can reject
// reuse of the same step and persist the last accepted one.
func Validate(secret, code string, t time.Time, skew int) (int64, bool, error) {
	key, err := decodeSecret(secret)
	if err != nil {
		return 0, false, err
	}
	clean := strings.TrimSpace(code)
	if len(clean) != Digits {
		return 0, false, nil
	}
	step := counter(t)
	var matched int64
	ok := false
	for offset := -skew; offset <= skew; offset++ {
		want := codeForCounter(key, step+int64(offset))
		// Compare every candidate in constant time and keep the first match;
		// do not return early on the first success alone, so timing does not
		// reveal which offset matched.
		if subtle.ConstantTimeCompare([]byte(want), []byte(clean)) == 1 && !ok {
			matched = step + int64(offset)
			ok = true
		}
	}
	return matched, ok, nil
}

// URI returns the otpauth:// URI that authenticator apps consume, either by
// scanning its QR code or by typing the secret.
func URI(username, secret string) string {
	label := url.PathEscape(Issuer + ":" + username)
	q := url.Values{}
	q.Set("secret", secret)
	q.Set("issuer", Issuer)
	q.Set("algorithm", "SHA1")
	q.Set("digits", fmt.Sprint(Digits))
	q.Set("period", fmt.Sprint(int(Period/time.Second)))
	return "otpauth://totp/" + label + "?" + q.Encode()
}
