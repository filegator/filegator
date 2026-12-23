package api

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/filegator/filegator/internal/auth"
	"github.com/filegator/filegator/internal/config"
	"github.com/filegator/filegator/internal/logger"
	"github.com/filegator/filegator/internal/router"
	"github.com/filegator/filegator/internal/security"
	"github.com/filegator/filegator/internal/sso"
	"github.com/filegator/filegator/internal/storage"
)

// Handoff handles GET /auth/sso and signs a visitor in from another
// application.
//
// The URL is signed with a per-application secret:
//
//	/auth/sso?user=alice&app=panel&exp=1750000000&nonce=<hex>&sig=<hex>
//	sig = HMAC-SHA256(secret, "user|app|exp|nonce")
//
// It is single-use and short-lived: the nonce is spent on first use, so a URL
// that leaks through browser history or a proxy log is worthless afterwards.
// On success the normal session cookie is issued and the browser is redirected
// to the file browser, which means from then on this is an ordinary session
// and nothing in the application needs to know how it started.
func (s *Server) Handoff(w http.ResponseWriter, r *http.Request, _ router.Params) {
	w.Header().Set("Cache-Control", "no-store")
	if s.SSO == nil {
		http.NotFound(w, r)
		return
	}
	query := r.URL.Query()

	// The handoff runs without a session, so state-changing protections do not
	// apply; the signature is the authorisation. It is still a GET because a
	// browser must be able to follow it as a redirect.
	handoff, err := s.SSO.Verify(
		s.Config.Get().SSO,
		query.Get("user"),
		query.Get("app"),
		parseInt64(query.Get("exp")),
		query.Get("nonce"),
		query.Get("sig"),
	)
	if err != nil {
		s.ssoFailure(r, query.Get("app"), err)
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
		return
	}

	resolved, err := sso.Resolve(handoff.Application, handoff.Username, s.Users(), s.ensureHome)
	if err != nil {
		s.ssoFailure(r, handoff.Application.Name, err)
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
		return
	}

	user := resolved.User
	var cookie *http.Cookie
	switch {
	case resolved.Ephemeral:
		// No account to read on the next request, so the authorisation travels
		// inside the signed cookie. The application name lets every request
		// re-check the policy that is configured now.
		cookie = s.Sessions.IssueWithClaims(user.Username, policyFingerprint(handoff.Application, user), sessionClaims(handoff.Application, user))
	case appGrantsAdmin(handoff.Application, user.Username):
		// A stored account promoted by this application: keep the account's
		// fingerprint, so editing the account still ends the session, and let
		// every request re-apply whatever admin list is configured then.
		stored, err := s.Users().Find(user.Username)
		if err != nil {
			s.ssoFailure(r, handoff.Application.Name, err)
			http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
			return
		}
		cookie = s.Sessions.IssueWithClaims(user.Username, s.Users().SessionFingerprint(stored), sessionClaims(handoff.Application, user))
	default:
		cookie = s.Sessions.Issue(user.Username, s.ssoFingerprint(handoff.Application, user))
	}
	http.SetCookie(w, cookie)
	if token, csrfErr := s.CSRF.IssueForSession(cookie.Value); csrfErr == nil {
		http.SetCookie(w, s.CSRF.Cookie(token))
	}

	fields := logger.Fields{
		"user":   user.Username,
		"app":    handoff.Application.Name,
		"mode":   handoff.Application.Mode,
		"target": user.HomeDir,
	}
	if resolved.Created {
		fields["created"] = true
	}
	if resolved.Ephemeral {
		fields["ephemeral"] = true
	}
	s.logEvent(r, user, logger.EventSSOLogin, "single sign-on", fields)

	// Redirect to the file browser, under the mount point when there is one.
	http.Redirect(w, r, s.BasePath()+"/", http.StatusSeeOther)
}

// resolveClaimSession re-checks a claims-bearing session against the
// configuration in force now. The cookie is signed, but its claims describe
// the authorisation as it was when the session was issued: an application can
// be removed, narrowed or have its secret rotated afterwards, and the old
// authorisation must not outlive that.
func (s *Server) resolveClaimSession(username, fingerprint string, claims security.Claims) (*auth.User, error) {
	// Older policy cookies carry no application name; without it nothing can
	// be re-checked, so they are not accepted.
	if claims.App == "" {
		return nil, sessionExpiredError()
	}
	app := s.Config.Get().SSO.FindSSOApplication(claims.App)
	if app == nil {
		// A promoted stored session outlives its application as the user's
		// ordinary account, which the stored fingerprint proves. A policy
		// session does not: its fingerprint is the policy one, so it fails
		// here and the visitor has to go back through the application.
		return s.resolveStoredClaim(username, fingerprint)
	}
	switch app.Mode {
	case config.SSOModePolicy:
		resolved, err := sso.Resolve(*app, username, s.Users(), s.ensureHome)
		if err != nil || !resolved.Ephemeral {
			return nil, sessionExpiredError()
		}
		if policyFingerprint(*app, resolved.User) != fingerprint {
			return nil, sessionExpiredError()
		}
		return resolved.User, nil
	case config.SSOModeExisting, config.SSOModeCreate:
		u, err := s.resolveStoredClaim(username, fingerprint)
		if err != nil {
			return nil, err
		}
		return sso.ApplyAdminList(u, *app), nil
	default:
		return nil, sessionExpiredError()
	}
}

// resolveStoredClaim validates a claims session that belongs to a stored
// account against that account's current fingerprint.
func (s *Server) resolveStoredClaim(username, fingerprint string) (*auth.User, error) {
	u, err := s.Users().Find(username)
	if err != nil || s.Users().SessionFingerprint(u) != fingerprint {
		return nil, sessionExpiredError()
	}
	return u, nil
}

// sessionExpiredError matches the answer given to a stored session whose
// record changed, so a revoked session always looks the same.
func sessionExpiredError() error {
	return Errorf(http.StatusUnauthorized, CodeUnauthorized, "session expired")
}

// sessionClaims renders the signed payload for an SSO-issued claims session.
func sessionClaims(app config.SSOApplication, u *auth.User) security.Claims {
	return security.Claims{
		Name:        u.Name,
		Role:        string(u.Role),
		Home:        u.HomeDir,
		Permissions: permissionStrings(u.Permissions),
		App:         app.Name,
	}
}

// appGrantsAdmin reports whether the application lists username as an
// administrator.
func appGrantsAdmin(app config.SSOApplication, username string) bool {
	return slices.Contains(app.AdminUsernames, username)
}

// ssoFingerprint binds a stored session to the user record, so changing the
// account still logs it out.
func (s *Server) ssoFingerprint(app config.SSOApplication, u *auth.User) string {
	if stored, err := s.Users().Find(u.Username); err == nil && u.HomeDir == stored.HomeDir &&
		len(u.Permissions) == len(stored.Permissions) {
		return s.Users().SessionFingerprint(stored)
	}
	h := sha256.New()
	for _, part := range []string{
		app.Name, app.Mode, u.Username, u.HomeDir, string(u.Role),
		strings.Join(permissionStrings(u.Permissions), ","),
	} {
		h.Write([]byte(strconv.Itoa(len(part)) + ":" + part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// policyFingerprint binds a policy session to the application and the exact
// authorisation it granted. The secret is part of it, so rotating a leaked
// secret also ends the sessions that application already opened.
func policyFingerprint(app config.SSOApplication, u *auth.User) string {
	h := sha256.New()
	for _, part := range []string{
		app.Name, app.Secret, app.Mode, u.Username, u.HomeDir, string(u.Role),
		strings.Join(permissionStrings(u.Permissions), ","),
	} {
		h.Write([]byte(strconv.Itoa(len(part)) + ":" + part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ensureHome creates a home folder for an account the handoff just created.
//
// Without it a newly created account would sign in and then be refused with
// "your home folder does not exist". A folder that already exists is fine: the
// template may point several users at one shared place.
func (s *Server) ensureHome(home string) error {
	root := s.ActiveStorage()
	if root == nil {
		return errors.New("sso: storage is not configured")
	}
	err := root.EnsureDir(home)
	if err != nil && !errors.Is(err, storage.ErrExists) {
		return err
	}
	return nil
}

// SSOFailure records a refused handoff.
//
// The reason is logged but never returned: an attacker must not be able to tell
// an unknown application from a bad signature, or an unknown user from a
// replayed URL.
func (s *Server) ssoFailure(r *http.Request, appName string, err error) {
	reason := "invalid"
	switch {
	case errors.Is(err, sso.ErrExpired):
		reason = "expired"
	case errors.Is(err, sso.ErrReplayed):
		reason = "replayed"
	case errors.Is(err, sso.ErrUnknownUser):
		reason = "unknown user"
	}
	s.Log.Warn(logger.EventSSOFailed, "single sign-on refused",
		logger.Fields{"app": appName, "reason": reason})
}

// SSOAuthRoutes registers the handoff endpoint.
func (s *Server) SSOAuthRoutes(rt *router.Router) {
	rt.Get("/auth/sso", s.Handoff)
}

// parseInt64 parses a decimal timestamp, returning 0 on failure so a malformed
// value can never be mistaken for a valid expiry.
func parseInt64(v string) int64 {
	n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
	if err != nil {
		return 0
	}
	return n
}

// permissionStrings renders permissions for a session claim.
func permissionStrings(perms []auth.Permission) []string {
	out := make([]string, len(perms))
	for i, p := range perms {
		out[i] = string(p)
	}
	return out
}
