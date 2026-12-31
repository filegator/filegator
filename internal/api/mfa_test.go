package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/filegator/filegator/internal/auth"
	"github.com/filegator/filegator/internal/auth/totp"
	"github.com/filegator/filegator/internal/config"
	"github.com/filegator/filegator/internal/security"
)

func setMFAPolicy(t *testing.T, e *env, policy config.MFAPolicy) {
	t.Helper()
	if err := e.srv.Config.Update(func(c *config.Config) error {
		c.MFA.Policy = policy
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func mfaEnv(t *testing.T, policy config.MFAPolicy) *env {
	t.Helper()
	e := newEnv(t)
	e.addUser("carol", "pw-carol", "/carol", auth.RoleUser, auth.PermRead)
	setMFAPolicy(t, e, policy)
	return e
}

// decodeChallenge reads the login envelope for an MFA account.
func decodeChallenge(t *testing.T, body []byte) MFAChallengeResponse {
	t.Helper()
	var envelope struct {
		Data MFAChallengeResponse `json:"data"`
	}
	if err := json.Unmarshal(body, &envelope); err != nil {
		t.Fatalf("decode challenge: %v (%s)", err, body)
	}
	return envelope.Data
}

func sessionCookie(rec interface{ Result() *http.Response }) string {
	for _, c := range rec.Result().Cookies() {
		if c.Name == security.CookieName && c.Value != "" {
			return c.Value
		}
	}
	return ""
}

func TestMFADisabledByDefaultLeavesLoginUnchanged(t *testing.T) {
	e := newEnv(t)
	e.addUser("carol", "pw-carol", "/carol", auth.RoleUser, auth.PermRead)

	// The default policy is disabled even though the provider supports MFA.
	if got := e.srv.Config.Get().MFA.Policy; got != config.MFAPolicyDisabled {
		t.Fatalf("default policy = %q", got)
	}
	rec := e.do(http.MethodPost, "/api/auth/login", `{"username":"carol","password":"pw-carol"}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("login status %d body %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "mfa_required") {
		t.Error("a password-only account must not be asked for a code")
	}
	var user UserResponse
	decode(t, rec, &user)
	if user.Username != "carol" || user.MFAEnabled {
		t.Errorf("user = %+v", user)
	}
	if sessionCookie(rec) == "" {
		t.Error("ordinary login did not issue a session")
	}
}

func TestMFAEnrollConfirmLoginAndReplay(t *testing.T) {
	e := mfaEnv(t, config.MFAPolicyUsers)
	session := e.login("carol", "pw-carol")

	// Capabilities advertise the feature and policy.
	rec := e.do(http.MethodGet, "/api/capabilities", "", session)
	var caps Capabilities
	decode(t, rec, &caps)
	if !caps.AuthMFA || caps.MFAPolicy != "users" {
		t.Errorf("capabilities = %+v", caps)
	}

	// Setup returns the secret, otpauth URI and an SVG QR code.
	rec = e.do(http.MethodPost, "/api/auth/mfa/setup", "", session)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup status %d body %s", rec.Code, rec.Body)
	}
	var setup MFASetupResponse
	decode(t, rec, &setup)
	if setup.Secret == "" || !strings.HasPrefix(setup.URI, "otpauth://totp/") {
		t.Errorf("setup = %+v", setup)
	}
	if !strings.Contains(setup.QRSVG, "<svg") || !strings.Contains(setup.QRSVG, "<path") {
		t.Error("setup did not include a QR SVG")
	}

	// Confirming the code turns MFA on and reissues the session cookie.
	codeNow, err := totp.Code(setup.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	rec = e.do(http.MethodPost, "/api/auth/mfa/enable", `{"code":"`+codeNow+`"}`, session)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable status %d body %s", rec.Code, rec.Body)
	}
	var enabled UserResponse
	decode(t, rec, &enabled)
	if !enabled.MFAEnabled {
		t.Error("enable did not report mfa_enabled")
	}
	newSession := sessionCookie(rec)
	if newSession == "" || newSession == session {
		t.Fatal("enabling MFA must reissue the session cookie")
	}
	if rec := e.do(http.MethodGet, "/api/auth/me", "", session); rec.Code != http.StatusUnauthorized {
		t.Errorf("old session status %d after enabling MFA, want 401", rec.Code)
	}
	if strings.Contains(rec.Body.String(), setup.Secret) {
		t.Error("the secret leaked in a response")
	}

	// Password login now returns a challenge and no session cookie.
	rec = e.do(http.MethodPost, "/api/auth/login", `{"username":"carol","password":"pw-carol"}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("login status %d body %s", rec.Code, rec.Body)
	}
	if sessionCookie(rec) != "" {
		t.Fatal("a session was issued before the second factor")
	}
	challenge := decodeChallenge(t, rec.Body.Bytes())
	if !challenge.MFARequired || challenge.Challenge == "" {
		t.Fatalf("challenge = %+v", challenge)
	}
	if strings.Contains(rec.Body.String(), setup.Secret) {
		t.Error("the secret leaked in the login response")
	}

	// The code used to enable is already spent; the next time step works.
	codeNext, _ := totp.Code(setup.Secret, time.Now().Add(totp.Period))
	rec = e.do(http.MethodPost, "/api/auth/mfa", `{"challenge":"`+challenge.Challenge+`","code":"`+codeNow+`"}`, "")
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("replayed enable code: status %d body %s", rec.Code, rec.Body)
	}
	rec = e.do(http.MethodPost, "/api/auth/mfa", `{"challenge":"`+challenge.Challenge+`","code":"`+codeNext+`"}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("complete mfa status %d body %s", rec.Code, rec.Body)
	}
	if sessionCookie(rec) == "" {
		t.Error("completing MFA did not issue a session")
	}
	var completed UserResponse
	decode(t, rec, &completed)
	if completed.Username != "carol" || !completed.MFAEnabled {
		t.Errorf("completed user = %+v", completed)
	}

	// Replaying the same challenge and code is refused.
	rec = e.do(http.MethodPost, "/api/auth/mfa", `{"challenge":"`+challenge.Challenge+`","code":"`+codeNext+`"}`, "")
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("replayed login code: status %d, want 401", rec.Code)
	}
	// A wrong code is refused and counts toward the lockout. Pick one that is
	// certainly not a valid code in the accepted window.
	wrong := "000000"
	for i := 0; i < 10; i++ {
		candidate := fmt.Sprintf("%06d", i)
		if candidate != codeNow && candidate != codeNext {
			wrong = candidate
			break
		}
	}
	rec = e.do(http.MethodPost, "/api/auth/mfa", `{"challenge":"`+challenge.Challenge+`","code":"`+wrong+`"}`, "")
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("wrong code status %d, want 401", rec.Code)
	}
}

// enrollLogin performs setup and confirmation for the signed-in account and
// returns the secret plus the session cookie reissued by enable.
func enrollLogin(t *testing.T, e *env, session string) (string, string) {
	t.Helper()
	rec := e.do(http.MethodPost, "/api/auth/mfa/setup", "", session)
	if rec.Code != http.StatusOK {
		t.Fatalf("setup status %d body %s", rec.Code, rec.Body)
	}
	var setup MFASetupResponse
	decode(t, rec, &setup)
	code, err := totp.Code(setup.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	rec = e.do(http.MethodPost, "/api/auth/mfa/enable", `{"code":"`+code+`"}`, session)
	if rec.Code != http.StatusOK {
		t.Fatalf("enable status %d body %s", rec.Code, rec.Body)
	}
	return setup.Secret, sessionCookie(rec)
}

func TestMFAPolicyDisabledSkipsCodes(t *testing.T) {
	e := mfaEnv(t, config.MFAPolicyUsers)
	session := e.login("carol", "pw-carol")
	if _, renewed := enrollLogin(t, e, session); renewed == "" {
		t.Fatal("enrolment did not reissue a session")
	}
	setMFAPolicy(t, e, config.MFAPolicyDisabled)

	rec := e.do(http.MethodPost, "/api/auth/login", `{"username":"carol","password":"pw-carol"}`, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("login status %d body %s", rec.Code, rec.Body)
	}
	if strings.Contains(rec.Body.String(), "mfa_required") {
		t.Error("disabled policy still required a code")
	}
	if sessionCookie(rec) == "" {
		t.Error("disabled policy did not issue a session")
	}

	// Turning the policy back on applies the stored enrolment again.
	setMFAPolicy(t, e, config.MFAPolicyUsers)
	rec = e.do(http.MethodPost, "/api/auth/login", `{"username":"carol","password":"pw-carol"}`, "")
	if !decodeChallenge(t, rec.Body.Bytes()).MFARequired {
		t.Error("re-enabled policy did not ask for a code")
	}
}

func TestMFAAdminsOnlyPolicy(t *testing.T) {
	e := mfaEnv(t, config.MFAPolicyAdmins)
	carol := e.login("carol", "pw-carol")
	if rec := e.do(http.MethodPost, "/api/auth/mfa/setup", "", carol); rec.Code != http.StatusForbidden {
		t.Errorf("ordinary user setup under admins policy: status %d, want 403", rec.Code)
	}

	admin := e.login("admin", "admin123")
	if rec := e.do(http.MethodPost, "/api/auth/mfa/setup", "", admin); rec.Code != http.StatusOK {
		t.Fatalf("admin setup under admins policy: status %d body %s", rec.Code, rec.Body)
	}
}

func TestMFADisableRequiresPassword(t *testing.T) {
	e := mfaEnv(t, config.MFAPolicyUsers)
	session := e.login("carol", "pw-carol")
	_, session = enrollLogin(t, e, session)

	rec := e.do(http.MethodPost, "/api/auth/mfa/disable", `{"password":"wrong"}`, session)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("disable with wrong password: status %d body %s", rec.Code, rec.Body)
	}
	if u, _ := e.srv.Users().Find("carol"); !u.MFAEnabled() {
		t.Fatal("wrong password still disabled MFA")
	}
	rec = e.do(http.MethodPost, "/api/auth/mfa/disable", `{"password":"pw-carol"}`, session)
	if rec.Code != http.StatusOK {
		t.Fatalf("disable status %d body %s", rec.Code, rec.Body)
	}
	var disabled UserResponse
	decode(t, rec, &disabled)
	if disabled.MFAEnabled {
		t.Error("disable did not report mfa_enabled false")
	}
	newSession := sessionCookie(rec)
	if newSession == "" || newSession == session {
		t.Error("disable must reissue the session cookie")
	}
	if rec := e.do(http.MethodGet, "/api/auth/me", "", session); rec.Code != http.StatusUnauthorized {
		t.Errorf("old session status %d after disable, want 401", rec.Code)
	}
	// Password login is ordinary again.
	rec = e.do(http.MethodPost, "/api/auth/login", `{"username":"carol","password":"pw-carol"}`, "")
	if strings.Contains(rec.Body.String(), "mfa_required") || sessionCookie(rec) == "" {
		t.Errorf("login after disable: %s", rec.Body)
	}
}

func TestMFAChallengeInvalidatedByPasswordChange(t *testing.T) {
	e := mfaEnv(t, config.MFAPolicyUsers)
	session := e.login("carol", "pw-carol")
	secret, _ := enrollLogin(t, e, session)

	rec := e.do(http.MethodPost, "/api/auth/login", `{"username":"carol","password":"pw-carol"}`, "")
	challenge := decodeChallenge(t, rec.Body.Bytes())
	code, _ := totp.Code(secret, time.Now().Add(totp.Period*2))

	// An administrator reset or password change between the steps must void
	// the outstanding challenge.
	if _, err := e.srv.Users().SetPassword("carol", "reset-password"); err != nil {
		t.Fatal(err)
	}
	rec = e.do(http.MethodPost, "/api/auth/mfa", `{"challenge":"`+challenge.Challenge+`","code":"`+code+`"}`, "")
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("stale challenge status %d, want 401", rec.Code)
	}
}

func TestMFAGuestCannotEnroll(t *testing.T) {
	e := mfaEnv(t, config.MFAPolicyUsers)
	if _, err := e.srv.Users().(auth.MFA).SetMFASecret("guest", "JBSWY3DPEHPK3PXP"); err == nil {
		t.Error("guest was allowed to enrol")
	}
}
