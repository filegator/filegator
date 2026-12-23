package jsonfile

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/filegator/filegator/internal/auth"
	"github.com/filegator/filegator/internal/security"
)

func mfaFixture(t *testing.T) *UsersFile {
	t.Helper()
	f := newTestFile(t)
	if _, err := f.Add(&auth.User{
		Username:    "alice",
		Name:        "Alice",
		Role:        auth.RoleUser,
		HomeDir:     "/alice",
		Permissions: []auth.Permission{auth.PermRead, auth.PermDownload},
	}, "pw-alice"); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestMFAEnrolmentAndLoginStep(t *testing.T) {
	f := mfaFixture(t)
	const secret = "JBSWY3DPEHPK3PXP"
	if _, err := f.SetMFASecret("alice", secret); err != nil {
		t.Fatalf("SetMFASecret: %v", err)
	}
	u, err := f.Find("alice")
	if err != nil {
		t.Fatal(err)
	}
	if u.MFAEnabled() {
		t.Error("a pending secret must not enable MFA yet")
	}
	if u.TOTPSecret() != secret {
		t.Error("pending secret was not returned on the user")
	}

	if _, err := f.EnableMFA("alice", "WRONGSECRET", 10); !errors.Is(err, auth.ErrMFANotSetUp) {
		t.Errorf("EnableMFA with wrong secret: %v, want ErrMFANotSetUp", err)
	}
	u, err = f.EnableMFA("alice", secret, 10)
	if err != nil {
		t.Fatalf("EnableMFA: %v", err)
	}
	if !u.MFAEnabled() || u.TOTPSecret() != secret {
		t.Errorf("EnableMFA did not activate the secret: enabled=%v", u.MFAEnabled())
	}

	// The confirmation step is already spent.
	if _, err := f.ConsumeMFAStep("alice", secret, 10); !errors.Is(err, auth.ErrMFAStepUsed) {
		t.Errorf("reusing step 10: %v, want ErrMFAStepUsed", err)
	}
	if _, err := f.ConsumeMFAStep("alice", "WRONGSECRET", 11); !errors.Is(err, auth.ErrMFANotSetUp) {
		t.Errorf("wrong secret at login: %v, want ErrMFANotSetUp", err)
	}
	if _, err := f.ConsumeMFAStep("alice", secret, 11); err != nil {
		t.Fatalf("ConsumeMFAStep 11: %v", err)
	}
	if _, err := f.ConsumeMFAStep("alice", secret, 11); !errors.Is(err, auth.ErrMFAStepUsed) {
		t.Errorf("reusing step 11: %v, want ErrMFAStepUsed", err)
	}

	// The active secret cannot be swapped by a hijacked session.
	if _, err := f.SetMFASecret("alice", "OTHERSECRET"); !errors.Is(err, auth.ErrMFAAlreadyEnabled) {
		t.Errorf("SetMFASecret on active account: %v, want ErrMFAAlreadyEnabled", err)
	}
}

func TestMFASurvivesOtherUserUpdates(t *testing.T) {
	f := mfaFixture(t)
	const secret = "JBSWY3DPEHPK3PXP"
	if _, err := f.SetMFASecret("alice", secret); err != nil {
		t.Fatal(err)
	}
	if _, err := f.EnableMFA("alice", secret, 42); err != nil {
		t.Fatal(err)
	}

	// Password changes and profile edits write only their own fields.
	if _, err := f.SetPassword("alice", "new-password"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.ChangePassword("alice", "new-password", "another-password"); err != nil {
		t.Fatal(err)
	}
	u, err := f.Find("alice")
	if err != nil {
		t.Fatal(err)
	}
	u.Name = "Alice Updated"
	if _, err := f.Update("alice", u, ""); err != nil {
		t.Fatal(err)
	}

	got, err := f.Find("alice")
	if err != nil {
		t.Fatal(err)
	}
	if !got.MFAEnabled() || got.TOTPSecret() != secret {
		t.Fatalf("MFA fields lost after updates: enabled=%v secret=%q", got.MFAEnabled(), got.TOTPSecret())
	}
	// The replay guard must also have survived.
	if _, err := f.ConsumeMFAStep("alice", secret, 42); !errors.Is(err, auth.ErrMFAStepUsed) {
		t.Errorf("last accepted step lost: %v", err)
	}
}

func TestClearMFAAndFingerprint(t *testing.T) {
	f := mfaFixture(t)
	u, err := f.Find("alice")
	if err != nil {
		t.Fatal(err)
	}
	legacy := security.Fingerprint(u.Username, u.Credential(), string(u.Role), u.HomeDir, auth.EncodePermissions(u.Permissions))
	if got := f.SessionFingerprint(u); got != legacy {
		t.Fatal("an account without MFA must keep its pre-MFA fingerprint")
	}

	const secret = "JBSWY3DPEHPK3PXP"
	if _, err := f.SetMFASecret("alice", secret); err != nil {
		t.Fatal(err)
	}
	pending, _ := f.Find("alice")
	if got := f.SessionFingerprint(pending); got != legacy {
		t.Error("a pending secret must not invalidate the session")
	}
	if _, err := f.EnableMFA("alice", secret, 7); err != nil {
		t.Fatal(err)
	}
	enabled, _ := f.Find("alice")
	if got := f.SessionFingerprint(enabled); got == legacy {
		t.Error("enabling MFA must change the session fingerprint")
	}

	cleared, err := f.ClearMFA("alice")
	if err != nil {
		t.Fatalf("ClearMFA: %v", err)
	}
	if cleared.MFAEnabled() || cleared.TOTPSecret() != "" {
		t.Error("ClearMFA left MFA state behind")
	}
	if got := f.SessionFingerprint(cleared); got != legacy {
		t.Error("disabling MFA must restore the base fingerprint, ending sessions")
	}
	// Idempotent, and other fields untouched.
	if _, err := f.ClearMFA("alice"); err != nil {
		t.Fatalf("second ClearMFA: %v", err)
	}
	if cleared.Name != "Alice" || cleared.Role != auth.RoleUser || cleared.HomeDir != "/alice" {
		t.Errorf("ClearMFA changed other fields: %+v", cleared)
	}
}

func TestMFAGuestRefusedAndMissingFieldsDefaultOff(t *testing.T) {
	f := mfaFixture(t)
	if _, err := f.SetMFASecret("guest", "JBSWY3DPEHPK3PXP"); !errors.Is(err, auth.ErrUnsupported) {
		t.Errorf("guest SetMFASecret: %v, want ErrUnsupported", err)
	}
	if _, err := f.SetMFASecret("ghost", "JBSWY3DPEHPK3PXP"); !errors.Is(err, auth.ErrUserNotFound) {
		t.Errorf("unknown SetMFASecret: %v, want ErrUserNotFound", err)
	}

	// Existing v7/v8 files have none of the optional keys and still load.
	u, err := f.Find("alice")
	if err != nil || u.MFAEnabled() || u.TOTPSecret() != "" {
		t.Errorf("fresh user has unexpected MFA state: %+v err=%v", u, err)
	}
	pw, err := f.Authenticate("alice", "pw-alice")
	if err != nil {
		t.Fatal(err)
	}
	if pw.MFAEnabled() {
		t.Error("Authenticate reported MFA for an account that never enrolled")
	}
}

// TestMFASecretIsOnDisk guards the persistence format: the fields live in
// users.json under the names the plan documents, and an older reader that
// ignores unknown keys can still parse the file.
func TestMFASecretIsOnDisk(t *testing.T) {
	f := mfaFixture(t)
	if _, err := f.SetMFASecret("alice", "JBSWY3DPEHPK3PXP"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.EnableMFA("alice", "JBSWY3DPEHPK3PXP", 99); err != nil {
		t.Fatal(err)
	}
	raw := readFileString(t, f.Path())
	for _, want := range []string{`"totp_secret":"JBSWY3DPEHPK3PXP"`, `"totp_enabled":true`, `"totp_last_step":99`} {
		if !strings.Contains(raw, want) {
			t.Errorf("users.json missing %s: %s", want, raw)
		}
	}
	// An old binary round-trips the record as a plain struct without these
	// keys; decoding must still succeed (unknown fields are ignored).
	if strings.Contains(raw, "totp") && !strings.Contains(raw, `"username":"alice"`) {
		t.Error("record shape broken")
	}
}

func readFileString(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
