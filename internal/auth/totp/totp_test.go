package totp

import (
	"strings"
	"testing"
	"time"
)

// RFC 6238 Appendix B test vectors use an 8-digit SHA-1 secret "1234567890"
// (ASCII) = base32 GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ. FileGator issues six
// digits, so each expected value is the last six digits of the RFC value.
func TestRFC6238Vectors(t *testing.T) {
	secret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	vectors := []struct {
		unix int64
		want string
	}{
		{59, "287082"},
		{1111111109, "081804"},
		{1111111111, "050471"},
		{1234567890, "005924"},
		{2000000000, "279037"},
		{20000000000, "353130"},
	}
	for _, v := range vectors {
		got, err := Code(secret, time.Unix(v.unix, 0))
		if err != nil {
			t.Fatalf("Code(%d): %v", v.unix, err)
		}
		if got != v.want {
			t.Errorf("Code(%d) = %s, want %s", v.unix, got, v.want)
		}
	}
}

func TestValidateWindowAndStep(t *testing.T) {
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	prev, _ := Code(secret, now.Add(-Period))
	cur, _ := Code(secret, now)
	next, _ := Code(secret, now.Add(Period))
	far, _ := Code(secret, now.Add(3*Period))

	if step, ok, err := Validate(secret, cur, now, 1); err != nil || !ok || step != counter(now) {
		t.Fatalf("current code rejected: step=%d ok=%v err=%v", step, ok, err)
	}
	if step, ok, _ := Validate(secret, prev, now, 1); !ok || step != counter(now)-1 {
		t.Errorf("previous step rejected: step=%d ok=%v", step, ok)
	}
	if step, ok, _ := Validate(secret, next, now, 1); !ok || step != counter(now)+1 {
		t.Errorf("next step rejected: step=%d ok=%v", step, ok)
	}
	if _, ok, _ := Validate(secret, far, now, 1); ok {
		t.Error("code three steps away accepted")
	}
	if _, ok, _ := Validate(secret, "12345", now, 1); ok {
		t.Error("short code accepted")
	}
}

func TestDecodeSecretTolerant(t *testing.T) {
	secret, err := GenerateSecret()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	cur, _ := Code(secret, now)
	spaced := " " + string([]byte(secret)[:4]) + " " + string([]byte(secret)[4:]) + " "
	if _, ok, err := Validate(spaced, cur, now, 1); err != nil || !ok {
		t.Fatalf("spaced secret rejected: ok=%v err=%v", ok, err)
	}
	lower := ""
	for _, r := range secret {
		if r >= 'A' && r <= 'Z' {
			r += 'a' - 'A'
		}
		lower += string(r)
	}
	if _, ok, err := Validate(lower, cur, now, 1); err != nil || !ok {
		t.Fatalf("lowercase secret rejected: ok=%v err=%v", ok, err)
	}
}

func TestURIContainsExpectedParameters(t *testing.T) {
	uri := URI("alice", "ABC234")
	for _, part := range []string{
		"otpauth://totp/FileGator:alice?",
		"secret=ABC234",
		"issuer=FileGator",
		"algorithm=SHA1",
		"digits=6",
		"period=30",
	} {
		if !strings.Contains(uri, part) {
			t.Errorf("URI %q missing %q", uri, part)
		}
	}
}
