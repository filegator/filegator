package share

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"
)

var testKey = []byte("0123456789abcdef0123456789abcdef")

func newTestManager(t *testing.T) *Manager {
	t.Helper()
	m, err := NewManager(testKey)
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return m
}

func validSpec() Spec {
	return Spec{
		Kind:      KindFile,
		Path:      "/team/alice/report.pdf",
		Backend:   BackendFingerprint("/srv/repository"),
		Owner:     "alice",
		OwnerName: "Alice",
		Lifetime:  7 * 24 * time.Hour,
	}
}

func TestIssueAndOpenRoundTrip(t *testing.T) {
	m := newTestManager(t)
	token, issued, err := m.Issue(validSpec())
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if !strings.HasPrefix(token, Prefix+".") {
		t.Fatalf("token %q does not start with %q", token, Prefix+".")
	}

	grant, err := m.Open(token, BackendFingerprint("/srv/repository"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if grant.ID == "" || grant.ID != issued.ID {
		t.Errorf("id = %q, issued = %q", grant.ID, issued.ID)
	}
	if grant.Path != "/team/alice/report.pdf" {
		t.Errorf("path = %q", grant.Path)
	}
	if grant.Kind != KindFile {
		t.Errorf("kind = %q", grant.Kind)
	}
	if grant.Owner != "alice" || grant.OwnerName != "Alice" {
		t.Errorf("owner = %q/%q", grant.Owner, grant.OwnerName)
	}
	if grant.FileName() != "report.pdf" {
		t.Errorf("file name = %q", grant.FileName())
	}
	if !grant.Expires.After(grant.Issued) {
		t.Errorf("expiry %v is not after issue %v", grant.Expires, grant.Issued)
	}
}

// A link must not reveal the path or the account to anyone holding the URL.
func TestTokenIsOpaque(t *testing.T) {
	m := newTestManager(t)
	token, _, err := m.Issue(validSpec())
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	for _, secret := range []string{"report", "alice", "team", "Alice"} {
		if strings.Contains(token, secret) {
			t.Errorf("token contains %q: %s", secret, token)
		}
	}
}

func TestNewManagerRejectsWrongKeyLengths(t *testing.T) {
	for _, size := range []int{0, 16, 31, 33, 64} {
		if _, err := NewManager(make([]byte, size)); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("key size %d: got %v, want ErrInvalidKey", size, err)
		}
	}
}

func TestIssueRejectsInvalidSpecs(t *testing.T) {
	cases := map[string]func(*Spec){
		"empty kind":      func(s *Spec) { s.Kind = "" },
		"unknown kind":    func(s *Spec) { s.Kind = "upload" },
		"empty path":      func(s *Spec) { s.Path = "" },
		"relative path":   func(s *Spec) { s.Path = "report.pdf" },
		"traversal":       func(s *Spec) { s.Path = "/team/../secret" },
		"unclean path":    func(s *Spec) { s.Path = "/team/./alice" },
		"nul byte":        func(s *Spec) { s.Path = "/team/a\x00b" },
		"empty backend":   func(s *Spec) { s.Backend = "" },
		"long backend":    func(s *Spec) { s.Backend = strings.Repeat("a", maxIDBytes+1) },
		"long owner":      func(s *Spec) { s.Owner = strings.Repeat("a", maxOwnerBytes+1) },
		"long owner name": func(s *Spec) { s.OwnerName = strings.Repeat("a", maxNameBytes+1) },
		"zero lifetime":   func(s *Spec) { s.Lifetime = 0 },
		"sub-second life": func(s *Spec) { s.Lifetime = 500 * time.Millisecond },
		"long path":       func(s *Spec) { s.Path = "/" + strings.Repeat("a", maxPathBytes) },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			spec := validSpec()
			mutate(&spec)
			if _, _, err := newTestManager(t).Issue(spec); !errors.Is(err, ErrInvalid) {
				t.Fatalf("got %v, want ErrInvalid", err)
			}
		})
	}
}

func TestOpenRejectsMalformedTokens(t *testing.T) {
	m := newTestManager(t)
	backend := BackendFingerprint("/srv/repository")
	for _, token := range []string{
		"",
		"v1",
		"v1.",
		"v1.!!!",
		"v2." + strings.Repeat("A", 40),
		"v1." + base64.RawURLEncoding.EncodeToString([]byte("short")),
	} {
		if _, err := m.Open(token, backend); !errors.Is(err, ErrInvalid) {
			t.Errorf("token %q: got %v, want ErrInvalid", token, err)
		}
	}
}

func TestOpenRejectsTampering(t *testing.T) {
	m := newTestManager(t)
	backend := BackendFingerprint("/srv/repository")
	token, _, err := m.Issue(validSpec())
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(token, Prefix+"."))
	if err != nil {
		t.Fatalf("decode: %v", err)
	}

	// Flip one bit in the ciphertext and one in the tag. Either change must be
	// detected, which is the whole reason for an AEAD.
	for name, at := range map[string]int{
		"ciphertext": nonceBytes + 1,
		"tag":        len(raw) - 1,
	} {
		t.Run(name, func(t *testing.T) {
			broken := append([]byte(nil), raw...)
			broken[at] ^= 0x01
			changed := Prefix + "." + base64.RawURLEncoding.EncodeToString(broken)
			if _, err := m.Open(changed, backend); !errors.Is(err, ErrInvalid) {
				t.Fatalf("got %v, want ErrInvalid", err)
			}
		})
	}
}

func TestOpenRejectsAnotherKey(t *testing.T) {
	m := newTestManager(t)
	token, _, err := m.Issue(validSpec())
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	other, err := NewManager([]byte("ffffffffffffffffffffffffffffffff"))
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	if _, err := other.Open(token, BackendFingerprint("/srv/repository")); !errors.Is(err, ErrInvalid) {
		t.Fatalf("got %v, want ErrInvalid", err)
	}
}

func TestOpenRejectsExpired(t *testing.T) {
	m := newTestManager(t)
	fixed := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	m.now = func() time.Time { return fixed }

	spec := validSpec()
	spec.Lifetime = time.Hour
	token, issued, err := m.Issue(spec)
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	backend := BackendFingerprint("/srv/repository")

	// Still valid one second before expiry.
	m.now = func() time.Time { return fixed.Add(time.Hour - time.Second) }
	if _, err := m.Open(token, backend); err != nil {
		t.Fatalf("before expiry: %v", err)
	}

	// Invalid exactly at expiry: the advertised time is inclusive of nothing.
	m.now = func() time.Time { return fixed.Add(time.Hour) }
	if _, err := m.Open(token, backend); !errors.Is(err, ErrExpired) {
		t.Fatalf("at expiry: got %v, want ErrExpired", err)
	}
	if !issued.Expires.Equal(fixed.Add(time.Hour)) {
		t.Errorf("issued expiry = %v", issued.Expires)
	}
}

func TestOpenRejectsWrongBackend(t *testing.T) {
	m := newTestManager(t)
	token, _, err := m.Issue(validSpec())
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if _, err := m.Open(token, BackendFingerprint("/srv/another")); !errors.Is(err, ErrWrongBackend) {
		t.Fatalf("got %v, want ErrWrongBackend", err)
	}
}

func TestTokensAreUnique(t *testing.T) {
	m := newTestManager(t)
	first, firstGrant, err := m.Issue(validSpec())
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	second, secondGrant, err := m.Issue(validSpec())
	if err != nil {
		t.Fatalf("Issue: %v", err)
	}
	if first == second {
		t.Fatal("two links to the same file produced the same token")
	}
	if firstGrant.ID == secondGrant.ID {
		t.Fatal("two links produced the same id")
	}
}

func TestBackendFingerprint(t *testing.T) {
	a := BackendFingerprint("/srv/repository")
	if len(a) != 16 {
		t.Fatalf("fingerprint length = %d, want 16", len(a))
	}
	if a != BackendFingerprint("/srv/repository") {
		t.Fatal("fingerprint is not stable")
	}
	if a == BackendFingerprint("/srv/other") {
		t.Fatal("different descriptions produced the same fingerprint")
	}
}

func TestKeyFingerprint(t *testing.T) {
	fp := KeyFingerprint(testKey)
	if len(fp) != 8 {
		t.Fatalf("fingerprint length = %d, want 8", len(fp))
	}
	if fp == KeyFingerprint([]byte("ffffffffffffffffffffffffffffffff")) {
		t.Fatal("different keys produced the same fingerprint")
	}
}

func TestGrantFileName(t *testing.T) {
	if got := (&Grant{Path: "/a/b/report.pdf"}).FileName(); got != "report.pdf" {
		t.Errorf("got %q", got)
	}
	var nilGrant *Grant
	if got := nilGrant.FileName(); got != "" {
		t.Errorf("nil grant returned %q", got)
	}
}
