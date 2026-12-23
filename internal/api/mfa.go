package api

import (
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/filegator/filegator/internal/auth"
	"github.com/filegator/filegator/internal/auth/totp"
	"github.com/filegator/filegator/internal/config"
	"github.com/filegator/filegator/internal/logger"
	"github.com/filegator/filegator/internal/qr"
	"github.com/filegator/filegator/internal/router"
	"github.com/filegator/filegator/internal/security"
)

// mfaChallengeTTL is how long a password success waits for the second factor.
// Long enough to open an authenticator app, short enough that a stolen
// challenge is not a persistent ticket.
const mfaChallengeTTL = 5 * time.Minute

// MFAChallengeResponse is the body of a login that needs a second factor. The
// challenge is a signed token carrying the account and record fingerprint; it
// is not a session cookie and grants no access on its own.
type MFAChallengeResponse struct {
	MFARequired bool   `json:"mfa_required"`
	Challenge   string `json:"challenge"`
}

// MFALoginRequest completes a login with a TOTP code.
type MFALoginRequest struct {
	Challenge string `json:"challenge"`
	Code      string `json:"code"`
}

// MFASetupResponse carries the enrolment material. The secret and URI are
// only shown to the signed-in user setting up their own factor.
type MFASetupResponse struct {
	Secret string `json:"secret"`
	URI    string `json:"uri"`
	QRSVG  string `json:"qr_svg"`
}

// MFACodeRequest carries a code for confirmation or login.
type MFACodeRequest struct {
	Code string `json:"code"`
}

// MFADisableRequest confirms disabling with the account password.
type MFADisableRequest struct {
	Password string `json:"password"`
}

// mfaStore returns the provider's MFA storage when the active provider
// supports it. Providers that do not implement auth.MFA simply have MFA off.
func (s *Server) mfaStore() (auth.MFA, bool) {
	if !s.Users().Capabilities().MFA {
		return nil, false
	}
	store, ok := s.Users().(auth.MFA)
	return store, ok
}

// mfaPolicy returns the active policy; the zero value is "disabled".
func (s *Server) mfaPolicy() config.MFAPolicy {
	return s.Config.Get().MFA.Policy
}

// mfaRequired reports whether a successful password login for u must still
// present a TOTP code. It requires all three: the provider can store secrets,
// the administrator enabled a policy, and this account enrolled. Otherwise
// the login is exactly what it was before MFA existed.
func (s *Server) mfaRequired(u *auth.User) bool {
	if !u.MFAEnabled() || s.mfaPolicy() == config.MFAPolicyDisabled {
		return false
	}
	_, ok := s.mfaStore()
	return ok
}

// canEnrollMFA reports whether u may set up two-factor authentication under
// the current policy. Guests have no password to protect, and providers
// without MFA storage cannot hold a secret.
func (s *Server) canEnrollMFA(u *auth.User) bool {
	if u.IsGuest() {
		return false
	}
	if _, ok := s.mfaStore(); !ok {
		return false
	}
	switch s.mfaPolicy() {
	case config.MFAPolicyAdmins:
		return u.IsAdmin()
	case config.MFAPolicyUsers:
		return true
	}
	return false
}

// issueSession sets a fresh session and CSRF cookie for u. Used whenever the
// record's fingerprint has just changed so the old cookie would be stale.
func (s *Server) issueSession(w http.ResponseWriter, u *auth.User) {
	cookie := s.Sessions.Issue(u.Username, s.Users().SessionFingerprint(u))
	http.SetCookie(w, cookie)
	if token, err := s.CSRF.IssueForSession(cookie.Value); err == nil {
		http.SetCookie(w, s.CSRF.Cookie(token))
	}
}

// CompleteMFA handles POST /api/auth/mfa. It verifies the TOTP code against a
// challenge issued by Login, then issues the session.
func (s *Server) CompleteMFA(w http.ResponseWriter, r *http.Request, _ router.Params) {
	if !security.SameOrigin(r) {
		WriteError(w, Errorf(http.StatusForbidden, CodeForbidden, "cross-origin request refused"))
		return
	}
	var req MFALoginRequest
	if err := DecodeJSON(w, r, &req, 64*1024); err != nil {
		WriteError(w, err)
		return
	}
	if strings.TrimSpace(req.Challenge) == "" || strings.TrimSpace(req.Code) == "" {
		WriteError(w, Errorf(http.StatusBadRequest, CodeBadRequest, "authentication code is required"))
		return
	}
	key := s.clientKey(r)
	ch, err := s.Sessions.VerifyChallenge(req.Challenge)
	if err != nil {
		WriteError(w, Errorf(http.StatusUnauthorized, CodeUnauthorized, "login expired, sign in again"))
		return
	}
	if s.Lockout.Blocked(key) {
		s.Log.Warn(logger.EventLoginLocked, "too many login attempts",
			logger.UserFields(logger.RequestFields(r), ch.Username))
		WriteError(w, Errorf(http.StatusTooManyRequests, CodeTooManyLogin, "too many attempts, try again later"))
		return
	}
	u, err := s.Users().Find(ch.Username)
	if err != nil || !s.mfaRequired(u) || s.Users().SessionFingerprint(u) != ch.Fingerprint {
		// The record changed since the password was accepted (password reset,
		// MFA cleared or policy turned off), or the challenge was forged.
		WriteError(w, Errorf(http.StatusUnauthorized, CodeUnauthorized, "login expired, sign in again"))
		return
	}
	secret := u.TOTPSecret()
	step, ok, err := totp.Validate(secret, req.Code, time.Now(), 1)
	if err != nil {
		WriteError(w, Errorf(http.StatusInternalServerError, CodeInternal, "two-factor authentication is misconfigured"))
		return
	}
	if ok {
		store, _ := s.mfaStore()
		_, err = store.ConsumeMFAStep(u.Username, secret, step)
		if errors.Is(err, auth.ErrMFAStepUsed) {
			ok = false
		} else if err != nil {
			WriteError(w, err)
			return
		}
	}
	if !ok {
		s.Lockout.Fail(key)
		s.Log.Warn(logger.EventMFAFailed, "authentication code rejected",
			logger.UserFields(logger.RequestFields(r), u.Username))
		WriteError(w, Errorf(http.StatusUnauthorized, CodeUnauthorized, "invalid authentication code"))
		return
	}
	s.Lockout.Reset(key)
	s.logEvent(r, u, logger.EventLogin, "logged in with two-factor authentication", nil)
	s.issueSession(w, u)
	WriteJSON(w, http.StatusOK, toUserResponse(u))
}

// SetupMFA handles POST /api/auth/mfa/setup. It generates a fresh secret,
// stores it as pending and returns the QR code and manual secret. Nothing is
// required at login until the user confirms a code with EnableMFA.
func (s *Server) SetupMFA(w http.ResponseWriter, r *http.Request, _ router.Params) {
	u, err := s.CurrentUser(r)
	if err != nil {
		WriteError(w, err)
		return
	}
	if err := s.RequireCSRF(r); err != nil {
		WriteError(w, err)
		return
	}
	store, ok := s.mfaStore()
	if !ok || !s.canEnrollMFA(u) {
		WriteError(w, Errorf(http.StatusForbidden, CodeForbidden, "two-factor authentication is not available for this account"))
		return
	}
	if u.MFAEnabled() {
		WriteError(w, Errorf(http.StatusConflict, CodeConflict, "two-factor authentication is already enabled"))
		return
	}
	secret, err := totp.GenerateSecret()
	if err != nil {
		WriteError(w, err)
		return
	}
	updated, err := store.SetMFASecret(u.Username, secret)
	if err != nil {
		if errors.Is(err, auth.ErrMFAAlreadyEnabled) {
			WriteError(w, Errorf(http.StatusConflict, CodeConflict, "two-factor authentication is already enabled"))
			return
		}
		WriteError(w, err)
		return
	}
	uri := totp.URI(updated.Username, secret)
	code, err := qr.Encode(uri)
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, MFASetupResponse{
		Secret: secret,
		URI:    uri,
		QRSVG:  code.SVG(220),
	})
}

// EnableMFA handles POST /api/auth/mfa/enable. The pending secret becomes
// active only after a code generated from it verifies.
func (s *Server) EnableMFA(w http.ResponseWriter, r *http.Request, _ router.Params) {
	u, err := s.CurrentUser(r)
	if err != nil {
		WriteError(w, err)
		return
	}
	if err := s.RequireCSRF(r); err != nil {
		WriteError(w, err)
		return
	}
	store, ok := s.mfaStore()
	if !ok || !s.canEnrollMFA(u) {
		WriteError(w, Errorf(http.StatusForbidden, CodeForbidden, "two-factor authentication is not available for this account"))
		return
	}
	var req MFACodeRequest
	if err := DecodeJSON(w, r, &req, 64*1024); err != nil {
		WriteError(w, err)
		return
	}
	if strings.TrimSpace(req.Code) == "" {
		WriteError(w, Errorf(http.StatusBadRequest, CodeBadRequest, "authentication code is required"))
		return
	}
	if u.MFAEnabled() || u.TOTPSecret() == "" {
		WriteError(w, Errorf(http.StatusConflict, CodeConflict, "two-factor authentication is not set up"))
		return
	}
	secret := u.TOTPSecret()
	step, valid, err := totp.Validate(secret, req.Code, time.Now(), 1)
	if err != nil {
		WriteError(w, Errorf(http.StatusInternalServerError, CodeInternal, "two-factor authentication is misconfigured"))
		return
	}
	if !valid {
		s.Log.Warn(logger.EventMFAFailed, "authentication code rejected during setup",
			logger.UserFields(logger.RequestFields(r), u.Username))
		WriteError(w, Errorf(http.StatusBadRequest, CodeBadRequest, "invalid authentication code"))
		return
	}
	updated, err := store.EnableMFA(u.Username, secret, step)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrMFAStepUsed):
			WriteError(w, Errorf(http.StatusBadRequest, CodeBadRequest, "invalid authentication code"))
		case errors.Is(err, auth.ErrMFANotSetUp):
			WriteError(w, Errorf(http.StatusConflict, CodeConflict, "two-factor authentication is not set up"))
		case errors.Is(err, auth.ErrMFAAlreadyEnabled):
			WriteError(w, Errorf(http.StatusConflict, CodeConflict, "two-factor authentication is already enabled"))
		default:
			WriteError(w, err)
		}
		return
	}
	s.logEvent(r, updated, logger.EventMFAEnabled, "two-factor authentication enabled", nil)
	// The fingerprint now covers the active secret, so the existing cookie is
	// stale. Reissue it for this browser; any other session is ended.
	s.issueSession(w, updated)
	WriteJSON(w, http.StatusOK, toUserResponse(updated))
}

// DisableMFA handles POST /api/auth/mfa/disable. The account password is
// required so a hijacked session cannot remove the second factor silently.
func (s *Server) DisableMFA(w http.ResponseWriter, r *http.Request, _ router.Params) {
	u, err := s.CurrentUser(r)
	if err != nil {
		WriteError(w, err)
		return
	}
	if err := s.RequireCSRF(r); err != nil {
		WriteError(w, err)
		return
	}
	store, ok := s.mfaStore()
	if !ok || u.IsGuest() {
		WriteError(w, Errorf(http.StatusForbidden, CodeForbidden, "two-factor authentication is not available for this account"))
		return
	}
	var req MFADisableRequest
	if err := DecodeJSON(w, r, &req, 64*1024); err != nil {
		WriteError(w, err)
		return
	}
	if req.Password == "" {
		WriteError(w, Errorf(http.StatusBadRequest, CodeBadRequest, "current password is incorrect"))
		return
	}
	if _, err := s.Users().Authenticate(u.Username, req.Password); err != nil {
		if errors.Is(err, auth.ErrInvalidPassword) || errors.Is(err, auth.ErrUserNotFound) {
			WriteError(w, Errorf(http.StatusForbidden, CodeForbidden, "current password is incorrect"))
			return
		}
		WriteError(w, err)
		return
	}
	updated, err := store.ClearMFA(u.Username)
	if err != nil {
		WriteError(w, err)
		return
	}
	s.logEvent(r, updated, logger.EventMFADisabled, "two-factor authentication disabled", nil)
	s.issueSession(w, updated)
	WriteJSON(w, http.StatusOK, toUserResponse(updated))
}
