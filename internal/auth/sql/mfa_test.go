package sql

import (
	"errors"
	"testing"

	"github.com/filegator/filegator/internal/auth"
)

func seedUser(t *testing.T, dialect Dialect, mfa bool) (*Provider, *fakeDriver) {
	t.Helper()
	return newFakeProviderColumns(t, dialect, map[string]row{
		"alice": {username: "alice", name: "Alice", role: "user", perms: "read|download", homedir: "/alice", password: hashFor(t, "pw-alice")},
		"guest": {username: "guest", name: "Guest", role: "guest", perms: "", homedir: "/", password: ""},
	}, mfa)
}

func TestMFAColumnsDetection(t *testing.T) {
	p, d := seedUser(t, MySQL, false)
	if p.detectMFA() {
		t.Error("detectMFA reported columns on a table without them")
	}
	// A table without the columns still reads users and reports MFA off.
	if p.Capabilities().MFA {
		t.Error("provider without columns claimed MFA capability")
	}
	u, err := p.Find("alice")
	if err != nil || u.Username != "alice" || u.MFAEnabled() {
		t.Fatalf("Find without MFA columns: %+v err=%v", u, err)
	}
	if _, err := p.SetMFASecret("alice", "SECRET"); !errors.Is(err, auth.ErrUnsupported) {
		t.Errorf("SetMFASecret without columns: %v, want ErrUnsupported", err)
	}
	if _, err := p.ClearMFA("alice"); !errors.Is(err, auth.ErrUnsupported) {
		t.Errorf("ClearMFA without columns: %v, want ErrUnsupported", err)
	}

	d.mfaColumns = true
	if !p.detectMFA() {
		t.Error("detectMFA missed columns that exist")
	}
}

func TestMFAEnrolmentAndReplayBothDialects(t *testing.T) {
	for _, dialect := range []Dialect{MySQL, Postgres} {
		t.Run(dialect.Name, func(t *testing.T) {
			p, _ := seedUser(t, dialect, true)
			const secret = "JBSWY3DPEHPK3PXP"

			// Base fingerprint is unchanged before enrolment.
			u, err := p.Find("alice")
			if err != nil {
				t.Fatal(err)
			}
			baseFingerprint := p.SessionFingerprint(u)

			if _, err := p.SetMFASecret("alice", secret); err != nil {
				t.Fatalf("SetMFASecret: %v", err)
			}
			pending, _ := p.Find("alice")
			if pending.MFAEnabled() || pending.TOTPSecret() != secret {
				t.Fatalf("pending state = enabled %v secret %q", pending.MFAEnabled(), pending.TOTPSecret())
			}
			if p.SessionFingerprint(pending) != baseFingerprint {
				t.Error("pending secret must not change the session fingerprint")
			}

			if _, err := p.EnableMFA("alice", "WRONG", 10); !errors.Is(err, auth.ErrMFANotSetUp) {
				t.Errorf("EnableMFA wrong secret: %v, want ErrMFANotSetUp", err)
			}
			enabled, err := p.EnableMFA("alice", secret, 10)
			if err != nil {
				t.Fatalf("EnableMFA: %v", err)
			}
			if !enabled.MFAEnabled() || enabled.TOTPSecret() != secret {
				t.Errorf("EnableMFA state: enabled=%v secret=%q", enabled.MFAEnabled(), enabled.TOTPSecret())
			}
			if p.SessionFingerprint(enabled) == baseFingerprint {
				t.Error("enabling MFA must change the session fingerprint")
			}
			// The cache was invalidated by the write, not left at pending.
			if fresh, _ := p.Find("alice"); !fresh.MFAEnabled() {
				t.Error("Find after enable returned stale cached state")
			}

			if _, err := p.SetMFASecret("alice", "OTHER"); !errors.Is(err, auth.ErrMFAAlreadyEnabled) {
				t.Errorf("SetMFASecret on enabled account: %v", err)
			}
			if _, err := p.EnableMFA("alice", secret, 11); !errors.Is(err, auth.ErrMFAAlreadyEnabled) {
				t.Errorf("second EnableMFA: %v, want ErrMFAAlreadyEnabled", err)
			}

			// The confirmation step is spent; the next step works once.
			if _, err := p.ConsumeMFAStep("alice", secret, 10); !errors.Is(err, auth.ErrMFAStepUsed) {
				t.Errorf("reused step 10: %v, want ErrMFAStepUsed", err)
			}
			if _, err := p.ConsumeMFAStep("alice", "WRONG", 11); !errors.Is(err, auth.ErrMFANotSetUp) {
				t.Errorf("wrong secret: %v, want ErrMFANotSetUp", err)
			}
			if _, err := p.ConsumeMFAStep("alice", secret, 11); err != nil {
				t.Fatalf("ConsumeMFAStep 11: %v", err)
			}
			if _, err := p.ConsumeMFAStep("alice", secret, 11); !errors.Is(err, auth.ErrMFAStepUsed) {
				t.Errorf("reused step 11: %v, want ErrMFAStepUsed", err)
			}
		})
	}
}

func TestMFAPreservedByAccountWritesAndCleared(t *testing.T) {
	for _, dialect := range []Dialect{MySQL, Postgres} {
		t.Run(dialect.Name, func(t *testing.T) {
			p, _ := seedUser(t, dialect, true)
			const secret = "JBSWY3DPEHPK3PXP"
			if _, err := p.SetMFASecret("alice", secret); err != nil {
				t.Fatal(err)
			}
			if _, err := p.EnableMFA("alice", secret, 42); err != nil {
				t.Fatal(err)
			}

			if _, err := p.SetPassword("alice", "new-password"); err != nil {
				t.Fatal(err)
			}
			if _, err := p.ChangePassword("alice", "new-password", "another-password"); err != nil {
				t.Fatal(err)
			}
			u, err := p.Find("alice")
			if err != nil {
				t.Fatal(err)
			}
			u.Name = "Alice Updated"
			if _, err := p.Update("alice", u, ""); err != nil {
				t.Fatal(err)
			}
			got, err := p.Find("alice")
			if err != nil {
				t.Fatal(err)
			}
			if !got.MFAEnabled() || got.TOTPSecret() != secret || got.Name != "Alice Updated" {
				t.Fatalf("account writes changed MFA state: %+v", got)
			}
			if _, err := p.ConsumeMFAStep("alice", secret, 42); !errors.Is(err, auth.ErrMFAStepUsed) {
				t.Errorf("last step lost: %v", err)
			}

			cleared, err := p.ClearMFA("alice")
			if err != nil {
				t.Fatalf("ClearMFA: %v", err)
			}
			if cleared.MFAEnabled() || cleared.TOTPSecret() != "" {
				t.Errorf("ClearMFA left state: enabled=%v secret=%q", cleared.MFAEnabled(), cleared.TOTPSecret())
			}
			if cleared.Name != "Alice Updated" || cleared.HomeDir != "/alice" {
				t.Errorf("ClearMFA changed other fields: %+v", cleared)
			}
			if _, err := p.ClearMFA("alice"); err != nil {
				t.Errorf("second ClearMFA: %v", err)
			}
			if _, err := p.EnableMFA("alice", secret, 43); !errors.Is(err, auth.ErrMFANotSetUp) {
				t.Errorf("EnableMFA after clear: %v, want ErrMFANotSetUp", err)
			}
		})
	}
}

func TestMFAGuestAndUnknownUsers(t *testing.T) {
	p, _ := seedUser(t, MySQL, true)
	if _, err := p.SetMFASecret("guest", "SECRET"); !errors.Is(err, auth.ErrUnsupported) {
		t.Errorf("guest SetMFASecret: %v, want ErrUnsupported", err)
	}
	if _, err := p.SetMFASecret("ghost", "SECRET"); !errors.Is(err, auth.ErrUserNotFound) {
		t.Errorf("unknown SetMFASecret: %v, want ErrUserNotFound", err)
	}
	if _, err := p.ClearMFA("ghost"); !errors.Is(err, auth.ErrUserNotFound) {
		t.Errorf("unknown ClearMFA: %v, want ErrUserNotFound", err)
	}
	if _, err := p.ConsumeMFAStep("ghost", "SECRET", 1); !errors.Is(err, auth.ErrUserNotFound) {
		t.Errorf("unknown ConsumeMFAStep: %v, want ErrUserNotFound", err)
	}
}

func TestScanUserHandlesNullMFAColumns(t *testing.T) {
	p, d := seedUser(t, Postgres, true)
	// A hand-migrated nullable column can yield NULL; scan must treat that as
	// disabled rather than fail the login.
	d.rows["alice"] = []row{{
		username: "alice", name: "Alice", role: "admin", perms: "read", homedir: "/", password: "x",
	}}
	u, err := p.Find("alice")
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if u.MFAEnabled() || u.TOTPSecret() != "" {
		t.Errorf("zeroed MFA columns produced state: enabled=%v", u.MFAEnabled())
	}
}
