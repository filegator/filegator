package api

import (
	"errors"
	"net/http"

	"github.com/filegator/filegator/internal/auth"
	"github.com/filegator/filegator/internal/logger"
	"github.com/filegator/filegator/internal/router"
	"github.com/filegator/filegator/internal/security"
)

// LoginRequest is the body of POST /api/auth/login.
type LoginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// UserResponse describes the logged-in user. It deliberately omits the
// password hash.
type UserResponse struct {
	Username    string   `json:"username"`
	Name        string   `json:"name"`
	Role        string   `json:"role"`
	HomeDir     string   `json:"homedir"`
	Permissions []string `json:"permissions"`
	// Guest marks an anonymous session, so the frontend shows "Log in"
	// instead of "Log out" and hides the admin button.
	Guest bool `json:"guest"`
	// MFAEnabled reports whether the account has an active second factor.
	// The secret is never part of a response.
	MFAEnabled bool `json:"mfa_enabled"`
}

func toUserResponse(u *auth.User) UserResponse {
	perms := make([]string, len(u.Permissions))
	for i, p := range u.Permissions {
		perms[i] = string(p)
	}
	return UserResponse{
		Username:    u.Username,
		Name:        u.Name,
		Role:        string(u.Role),
		HomeDir:     u.HomeDir,
		Permissions: perms,
		Guest:       u.IsGuest(),
		MFAEnabled:  u.MFAEnabled(),
	}
}

// Login handles POST /api/auth/login.
func (s *Server) Login(w http.ResponseWriter, r *http.Request, _ router.Params) {
	if !security.SameOrigin(r) {
		WriteError(w, Errorf(http.StatusForbidden, CodeForbidden, "cross-origin request refused"))
		return
	}
	key := s.clientKey(r)
	var req LoginRequest
	if err := DecodeJSON(w, r, &req, 64*1024); err != nil {
		WriteError(w, err)
		return
	}
	if req.Username == "" || req.Password == "" {
		WriteError(w, Errorf(http.StatusBadRequest, CodeBadRequest, "username and password are required"))
		return
	}

	// The lockout is checked after the body is read so the log entry can name
	// the account being tried, which is what an administrator investigates.
	if s.Lockout.Blocked(key) {
		s.Log.Warn(logger.EventLoginLocked, "too many login attempts",
			logger.UserFields(logger.RequestFields(r), req.Username))
		WriteError(w, Errorf(http.StatusTooManyRequests, CodeTooManyLogin, "too many attempts, try again later"))
		return
	}

	u, err := s.Users().Authenticate(req.Username, req.Password)
	if err != nil {
		s.Lockout.Fail(key)
		// Both "unknown user" and "wrong password" return the same message so
		// the response does not reveal which usernames exist.
		if errors.Is(err, auth.ErrUserNotFound) || errors.Is(err, auth.ErrInvalidPassword) {
			s.Log.Warn(logger.EventLoginFailed, "login failed",
				logger.UserFields(logger.RequestFields(r), req.Username))
			WriteError(w, Errorf(http.StatusUnauthorized, CodeUnauthorized, "invalid username or password"))
			return
		}
		WriteError(w, err)
		return
	}

	// Accounts with a second factor stop here: no session is issued until the
	// code is verified, and the signed challenge binds this password success
	// to the account record. Accounts without MFA, or while the feature is
	// off, continue exactly as before.
	if s.mfaRequired(u) {
		challenge := s.Sessions.IssueChallenge(u.Username, s.Users().SessionFingerprint(u), mfaChallengeTTL)
		WriteJSON(w, http.StatusOK, MFAChallengeResponse{MFARequired: true, Challenge: challenge})
		return
	}

	s.Lockout.Reset(key)
	s.logEvent(r, u, logger.EventLogin, "logged in", nil)
	// Rotate the CSRF token with the new session: a pre-login token must not
	// survive a login, and the new token is bound to the session cookie value.
	sessionCookie := s.Sessions.Issue(u.Username, s.Users().SessionFingerprint(u))
	http.SetCookie(w, sessionCookie)
	if token, err := s.CSRF.IssueForSession(sessionCookie.Value); err == nil {
		http.SetCookie(w, s.CSRF.Cookie(token))
	}
	WriteJSON(w, http.StatusOK, toUserResponse(u))
}

// Logout handles POST /api/auth/logout.
func (s *Server) Logout(w http.ResponseWriter, r *http.Request, _ router.Params) {
	if !security.SameOrigin(r) {
		WriteError(w, Errorf(http.StatusForbidden, CodeForbidden, "cross-origin request refused"))
		return
	}
	if !s.LogoutAllowed() {
		// The administrator turned logout off (usual with SSO, where the
		// identity provider holds the session). Refusing here as well as
		// hiding the button means the rule cannot be bypassed by calling the
		// endpoint directly.
		WriteError(w, Errorf(http.StatusForbidden, CodeForbidden, "logout is disabled"))
		return
	}
	// The session is resolved only to name the account in the log; a logout
	// with an already-invalid session is still a successful logout.
	if u, err := s.CurrentUser(r); err == nil {
		s.logEvent(r, u, logger.EventLogout, "logged out", nil)
	}
	http.SetCookie(w, s.Sessions.Clear())
	http.SetCookie(w, s.CSRF.Clear())
	WriteNoContent(w)
}

// Me handles GET /api/auth/me. It returns 401 when nobody is logged in, which
// the frontend uses to decide whether to show the login screen.
func (s *Server) Me(w http.ResponseWriter, r *http.Request, _ router.Params) {
	// Reissue the CSRF cookie whenever it is missing, even for a valid
	// session. The session cookie is persistent, while the CSRF cookie is a
	// session cookie, so a browser that discarded session cookies (closed and
	// reopened, restored a tab) came back signed in but unable to POST:
	// sharing a file or saving any setting failed with "csrf token missing or
	// invalid" until the next login. Me is the page's first request, so this
	// is the place that refills it.
	if token, fresh, err := s.CSRF.Token(r); err == nil && fresh {
		http.SetCookie(w, s.CSRF.Cookie(token))
	}
	u, err := s.CurrentUser(r)
	if err != nil {
		WriteError(w, err)
		return
	}
	WriteJSON(w, http.StatusOK, toUserResponse(u))
}

// Routes registers authentication endpoints.
func (s *Server) AuthRoutes(rt *router.Router) {
	rt.Post("/api/auth/login", s.Login)
	rt.Post("/api/auth/mfa", s.CompleteMFA)
	rt.Post("/api/auth/mfa/setup", s.SetupMFA)
	rt.Post("/api/auth/mfa/enable", s.EnableMFA)
	rt.Post("/api/auth/mfa/disable", s.DisableMFA)
	rt.Post("/api/auth/logout", s.Logout)
	rt.Post("/api/auth/password", s.ChangePassword)
	rt.Get("/api/auth/me", s.Me)
}
