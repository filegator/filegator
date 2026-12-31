package security

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"
)

func testSessions(t *testing.T) *Sessions {
	t.Helper()
	key := bytes.Repeat([]byte{7}, MinKeyBytes)
	s, err := NewSessions(key, time.Hour, false)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestChallengeRoundTrip(t *testing.T) {
	s := testSessions(t)
	token := s.IssueChallenge("alice", "fp-1", 5*time.Minute)
	c, err := s.VerifyChallenge(token)
	if err != nil {
		t.Fatalf("VerifyChallenge: %v", err)
	}
	if c.Username != "alice" || c.Fingerprint != "fp-1" {
		t.Errorf("challenge = %+v", c)
	}
	if time.Until(c.Expires) > 5*time.Minute || time.Until(c.Expires) < 4*time.Minute {
		t.Errorf("expiry %v not about five minutes away", c.Expires)
	}
}

func TestChallengeTamperAndExpiry(t *testing.T) {
	s := testSessions(t)
	token := s.IssueChallenge("alice", "fp-1", 5*time.Minute)

	// Change the last signature character to a different one; writing a fixed
	// "0" left the token unchanged whenever the signature already ended in 0.
	tampered := token[:len(token)-1] + "0"
	if strings.HasSuffix(token, "0") {
		tampered = token[:len(token)-1] + "1"
	}
	if _, err := s.VerifyChallenge(tampered); err == nil {
		t.Error("tampered signature accepted")
	}
	parts := bytes.Split([]byte(token), []byte("|"))
	parts[1] = []byte("Ym9i") // "bob"
	if _, err := s.VerifyChallenge(string(bytes.Join(parts, []byte("|")))); !errors.Is(err, ErrBadSignature) {
		t.Errorf("tampered username: err = %v, want ErrBadSignature", err)
	}
	if _, err := s.VerifyChallenge(s.IssueChallenge("alice", "fp-1", -time.Second)); !errors.Is(err, ErrSessionExpired) {
		t.Errorf("expired challenge: err = %v, want ErrSessionExpired", err)
	}
	if _, err := s.VerifyChallenge("c1|not|enough"); !errors.Is(err, ErrMalformedCookie) {
		t.Errorf("malformed challenge: err = %v, want ErrMalformedCookie", err)
	}
	otherKey := bytes.Repeat([]byte{9}, MinKeyBytes)
	other, _ := NewSessions(otherKey, time.Hour, false)
	if _, err := other.VerifyChallenge(token); err == nil {
		t.Error("challenge verified under a different key")
	}
}
