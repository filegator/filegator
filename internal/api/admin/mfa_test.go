package admin

import (
	"net/http"
	"strings"
	"testing"

	"github.com/filegator/filegator/internal/api"
	"github.com/filegator/filegator/internal/auth"
	"github.com/filegator/filegator/internal/config"
)

func TestAdminClearMFA(t *testing.T) {
	e := adminEnv(t)
	e.addUser("carol", "pw-carol", "/carol", auth.RoleUser, auth.PermRead)
	store := e.srv.Users().(auth.MFA)
	if _, err := store.SetMFASecret("carol", "JBSWY3DPEHPK3PXP"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnableMFA("carol", "JBSWY3DPEHPK3PXP", 3); err != nil {
		t.Fatal(err)
	}

	// The list shows the state without exposing the secret.
	var users []AdminUser
	rec := e.req(http.MethodGet, "/api/admin/users", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("list users status %d body %s", rec.Code, rec.Body)
	}
	decode(t, rec, &users)
	found := false
	for _, u := range users {
		if u.Username == "carol" {
			found = true
			if !u.MFAEnabled {
				t.Error("carol should be listed with mfa_enabled")
			}
		}
	}
	if !found {
		t.Fatal("carol missing from user list")
	}

	rec = e.submit("/api/admin/users/carol/mfa/clear", `{}`)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("clear status %d body %s", rec.Code, rec.Body)
	}
	u, err := e.srv.Users().Find("carol")
	if err != nil {
		t.Fatal(err)
	}
	if u.MFAEnabled() || u.TOTPSecret() != "" {
		t.Error("admin clear left the secret behind")
	}
	if u.Role != auth.RoleUser || u.HomeDir != "/carol" {
		t.Errorf("admin clear changed other fields: %+v", u)
	}

	// Clearing again is harmless.
	if rec := e.submit("/api/admin/users/carol/mfa/clear", `{}`); rec.Code != http.StatusNoContent {
		t.Errorf("second clear status %d", rec.Code)
	}
}

func TestAdminClearMFARefusesOrdinaryUserAndUnknown(t *testing.T) {
	e := adminEnv(t)
	e.addUser("carol", "pw-carol", "/carol", auth.RoleUser, auth.PermRead)
	userSession := e.login("carol", "pw-carol")

	// A non-administrator cannot call the admin endpoint.
	req := e.do(http.MethodPost, "/api/admin/users/carol/mfa/clear", "{}", userSession)
	if req.Code != http.StatusForbidden {
		t.Errorf("non-admin clear status %d, want 403", req.Code)
	}
	rec := e.submit("/api/admin/users/ghost/mfa/clear", `{}`)
	if rec.Code != http.StatusNotFound {
		t.Errorf("unknown user clear status %d, want 404", rec.Code)
	}
}

func TestAuthConfigMFAPolicyThreeWay(t *testing.T) {
	e := adminEnv(t)

	var auth AuthConfig
	rec := e.req(http.MethodGet, "/api/admin/auth", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("get auth status %d body %s", rec.Code, rec.Body)
	}
	decode(t, rec, &auth)
	if auth.MFAPolicy != "disabled" {
		t.Errorf("default mfa_policy = %q, want disabled", auth.MFAPolicy)
	}

	for _, policy := range []string{"admins", "users", "disabled"} {
		rec = e.submit("/api/admin/auth", `{"type":"json","mfa_policy":"`+policy+`"}`)
		if rec.Code != http.StatusOK {
			t.Fatalf("set %s: status %d body %s", policy, rec.Code, rec.Body)
		}
		decode(t, rec, &auth)
		if auth.MFAPolicy != policy {
			t.Errorf("saved mfa_policy = %q, want %q", auth.MFAPolicy, policy)
		}
		if got := string(e.srv.Config.Get().MFA.Policy); got != policy {
			t.Errorf("config policy = %q, want %q", got, policy)
		}
	}

	// An auth switch that does not mention the option keeps the stored policy.
	rec = e.submit("/api/admin/auth", `{"type":"json","mfa_policy":"users"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("set users: %d %s", rec.Code, rec.Body)
	}
	rec = e.submit("/api/admin/auth", `{"type":"json"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("omitted policy: %d %s", rec.Code, rec.Body)
	}
	decode(t, rec, &auth)
	if auth.MFAPolicy != "users" {
		t.Errorf("omitted policy changed it to %q", auth.MFAPolicy)
	}

	rec = e.submit("/api/admin/auth", `{"type":"json","mfa_policy":"everyone"}`)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("invalid policy status %d, want 400", rec.Code)
	}
	if got := string(e.srv.Config.Get().MFA.Policy); got != "users" {
		t.Errorf("invalid policy changed config to %q", got)
	}
}

func TestCheckMFAPolicy(t *testing.T) {
	cases := []struct {
		name       string
		authType   string
		policy     string
		available  bool
		wantReject bool
	}{
		{"disabled works without columns", "mysql", "disabled", false, false},
		{"sql without columns refuses enabled policy", "mysql", "users", false, true},
		{"postgres without columns refuses admins policy", "postgres", "admins", false, true},
		{"sql with columns accepts", "mysql", "users", true, false},
		{"json accepts", "json", "admins", true, false},
		{"ldap is left alone", "ldap", "users", false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := checkMFAPolicy(c.authType, config.MFAPolicy(c.policy), c.available)
			if (err != nil) != c.wantReject {
				t.Fatalf("err = %v, wantReject = %v", err, c.wantReject)
			}
			if err != nil && !strings.Contains(err.Error(), "database.md") {
				t.Errorf("refusal lacks migration hint: %v", err)
			}
		})
	}
}

var _ = api.Capabilities{}
