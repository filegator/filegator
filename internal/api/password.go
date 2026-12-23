package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/filegator/filegator/internal/auth"
	"github.com/filegator/filegator/internal/logger"
	"github.com/filegator/filegator/internal/router"
)

// ChangePasswordRequest changes the caller's own password.
type ChangePasswordRequest struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// ChangePassword handles POST /api/auth/password. Users may change their own
// password; the current one must be given so a hijacked session cannot take
// the account over.
func (s *Server) ChangePassword(w http.ResponseWriter, r *http.Request, _ router.Params) {
	u, err := s.CurrentUser(r)
	if err != nil {
		WriteError(w, err)
		return
	}
	if !s.PasswordChangeAllowed() {
		// The administrator turned self-service off. Refusing here as well as
		// hiding the button means the rule cannot be bypassed by calling the
		// endpoint directly.
		WriteError(w, Errorf(http.StatusForbidden, CodeForbidden, "changing your own password is disabled"))
		return
	}
	if err := s.RequireCSRF(r); err != nil {
		WriteError(w, err)
		return
	}

	var req ChangePasswordRequest
	if err := DecodeJSON(w, r, &req, maxJSONBody); err != nil {
		WriteError(w, err)
		return
	}
	if strings.TrimSpace(req.NewPassword) == "" {
		WriteError(w, Errorf(http.StatusBadRequest, CodeBadRequest, "new password is required"))
		return
	}

	// Verify the current password and write the new one in a single provider
	// operation. The provider updates only the password hash, so a concurrent
	// administrator change to the role, home folder, permissions or password
	// is never overwritten by a stale account snapshot.
	updated, err := s.Users().ChangePassword(u.Username, req.CurrentPassword, req.NewPassword)
	if err != nil {
		if errors.Is(err, auth.ErrInvalidPassword) || errors.Is(err, auth.ErrUserNotFound) {
			// A wrong current password on a live session is worth a warning:
			// it is what a stolen cookie being used to take over looks like.
			s.logEvent(r, u, logger.EventPasswordChanged, "password change refused: wrong current password", nil)
			WriteError(w, Errorf(http.StatusForbidden, CodeForbidden, "current password is incorrect"))
			return
		}
		WriteError(w, err)
		return
	}

	s.logEvent(r, u, logger.EventPasswordChanged, "own password changed", nil)

	// The session fingerprint covers the password hash, so the existing cookie
	// is now stale. Issue a fresh session and rotate the CSRF token with it;
	// the old token was bound to the old session cookie.
	sessionCookie := s.Sessions.Issue(updated.Username, s.Users().SessionFingerprint(updated))
	http.SetCookie(w, sessionCookie)
	if token, err := s.CSRF.IssueForSession(sessionCookie.Value); err == nil {
		http.SetCookie(w, s.CSRF.Cookie(token))
	}
	WriteJSON(w, http.StatusOK, toUserResponse(updated))
}
