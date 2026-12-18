package api

import (
	"errors"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/filegator/filegator/internal/auth"
	"github.com/filegator/filegator/internal/logger"
	"github.com/filegator/filegator/internal/router"
	"github.com/filegator/filegator/internal/share"
	"github.com/filegator/filegator/internal/storage"
)

// shareHolder stores the active share-token manager. The administrator can
// rotate the key while the server runs, so access is synchronized and the old
// manager is replaced atomically.
type shareHolder struct {
	mu      sync.RWMutex
	manager *share.Manager
}

func (h *shareHolder) current() *share.Manager {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.manager
}

func (h *shareHolder) set(m *share.Manager) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.manager = m
}

// SetShareManager installs a manager. It exists for tests and for startup;
// ReloadShareManager is what the admin endpoints use after saving the key.
func (s *Server) SetShareManager(m *share.Manager) { s.shares.set(m) }

// ReloadShareManager rebuilds the manager from the current configuration.
//
// It is called after startup, after the sharing settings are saved and after a
// key rotation. Sharing switched off, or enabled without a usable key, leaves
// no manager: every share endpoint then answers as if the token did not exist.
func (s *Server) ReloadShareManager() error {
	cfg := s.Config.Get()
	if !cfg.Sharing.Enabled {
		s.shares.set(nil)
		return nil
	}
	key, err := cfg.SharingKeyBytes()
	if err != nil {
		return err
	}
	if len(key) == 0 {
		s.shares.set(nil)
		return nil
	}
	manager, err := share.NewManager(key)
	if err != nil {
		return err
	}
	s.shares.set(manager)
	return nil
}

// OpenShare verifies a token against the current configuration and storage.
//
// A disabled feature, a missing key, an unknown store and an untrustworthy
// token all return a share package error; callers map them to the same
// response so a link cannot be used to probe the installation.
func (s *Server) OpenShare(token string) (*share.Grant, error) {
	cfg := s.Config.Get()
	if !cfg.Sharing.Enabled {
		return nil, share.ErrInvalid
	}
	manager := s.shares.current()
	if manager == nil {
		return nil, share.ErrInvalid
	}
	return manager.Open(token, share.BackendFingerprint(s.StorageDescription()))
}

// CreateShare handles POST /api/shares.
//
// The link is a bearer capability: it works without an account until it
// expires, so creating one is restricted to signed-in accounts that can
// download the file. Guests are refused even though they hold "download":
// there is no accountable owner behind an anonymous session.
func (s *Server) CreateShare(w http.ResponseWriter, r *http.Request, u *auth.User, fsys storage.FS) {
	if u.IsGuest() {
		WriteError(w, Errorf(http.StatusForbidden, CodeForbidden, "guest access cannot create share links"))
		return
	}
	cfg := s.Config.Get()
	if !cfg.Sharing.Enabled {
		WriteError(w, Errorf(http.StatusForbidden, CodeForbidden, "sharing is disabled"))
		return
	}
	if !cfg.Sharing.AllowUsers && !u.IsAdmin() {
		WriteError(w, Errorf(http.StatusForbidden, CodeForbidden, "only administrators may create share links"))
		return
	}
	manager := s.shares.current()
	if manager == nil {
		WriteError(w, Errorf(http.StatusServiceUnavailable, CodeInternal, "sharing is not available"))
		return
	}

	var req PathRequest
	if err := DecodeJSON(w, r, &req, maxJSONBody); err != nil {
		WriteError(w, err)
		return
	}
	p := strings.TrimSpace(req.Path)
	if p == "" {
		WriteError(w, Errorf(http.StatusBadRequest, CodeBadRequest, "path is required"))
		return
	}
	clean, err := storage.CleanPath(p)
	if err != nil {
		s.writeStorageError(w, r, u, "clean share path", p, err)
		return
	}
	entry, err := fsys.Stat(clean)
	if err != nil {
		s.writeStorageError(w, r, u, "stat share target", clean, err)
		return
	}
	if entry.IsDir {
		// v1 shares files only. The token already carries a kind, so folder
		// links can be added without changing the format.
		WriteError(w, Errorf(http.StatusBadRequest, CodeBadRequest, "only files can be shared"))
		return
	}

	home := u.HomeDir
	if u.IsAdmin() {
		// Administrators see the storage root regardless of their stored home.
		home = "/"
	}
	if home == "" {
		home = "/"
	}
	rootPath := path.Join(home, clean)
	if !strings.HasPrefix(rootPath, "/") {
		rootPath = "/" + rootPath
	}

	lifetime := time.Duration(cfg.Sharing.Lifetime) * time.Second
	token, grant, err := manager.Issue(share.Spec{
		Kind:      share.KindFile,
		Path:      rootPath,
		Backend:   share.BackendFingerprint(s.StorageDescription()),
		Owner:     u.Username,
		OwnerName: u.Name,
		Lifetime:  lifetime,
	})
	if err != nil {
		WriteError(w, err)
		return
	}

	s.logEvent(r, u, logger.EventShareCreated, "share link created", logger.Fields{
		"id":      grant.ID,
		"path":    rootPath,
		"expires": grant.Expires.Format(time.RFC3339),
	})
	WriteJSON(w, http.StatusCreated, struct {
		Token     string `json:"token"`
		ExpiresAt string `json:"expires_at"`
	}{
		Token:     token,
		ExpiresAt: grant.Expires.Format(time.RFC3339),
	})
}

// ShareMetadata is the public description of a link, everything the landing
// page needs and nothing more: the storage path and the owner's login stay out
// of it.
type ShareMetadata struct {
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Size      int64  `json:"size"`
	Modified  string `json:"modified"`
	ExpiresAt string `json:"expires_at"`
	SharedBy  string `json:"shared_by"`
	Inline    bool   `json:"inline"`
}

// ShareInfo handles GET /api/share/{token}.
func (s *Server) ShareInfo(w http.ResponseWriter, r *http.Request, p router.Params) {
	grant, err := s.OpenShare(p["token"])
	if err != nil {
		s.writeShareError(w, err)
		return
	}
	if grant.Kind != share.KindFile {
		// Folder links are not served yet; the token format already carries
		// the kind so this branch can grow without a format change.
		s.writeShareError(w, share.ErrInvalid)
		return
	}
	fsys, err := s.shareFS()
	if err != nil {
		s.writeStorageError(w, r, nil, "open share storage", "/", err)
		return
	}
	entry, err := fsys.Stat(grant.Path)
	if err != nil {
		WriteError(w, shareGone())
		return
	}
	if entry.IsDir {
		WriteError(w, shareGone())
		return
	}

	s.logShareAccess(r, "/api/share/[redacted]", grant)
	WriteJSON(w, http.StatusOK, ShareMetadata{
		Name:      grant.FileName(),
		Kind:      grant.Kind,
		Size:      entry.Size,
		Modified:  entry.Modified.UTC().Format(time.RFC3339),
		ExpiresAt: grant.Expires.Format(time.RFC3339),
		SharedBy:  grant.OwnerName,
		Inline:    s.isInline(entry.Name),
	})
}

// DownloadShare handles GET /s/{token}/download.
//
// The token is verified on every request, so revoking a key or disabling
// sharing takes effect immediately even for a browser that cached the page.
func (s *Server) DownloadShare(w http.ResponseWriter, r *http.Request, p router.Params) {
	grant, err := s.OpenShare(p["token"])
	if err != nil {
		s.writeShareError(w, err)
		return
	}
	if grant.Kind != share.KindFile {
		s.writeShareError(w, share.ErrInvalid)
		return
	}
	fsys, err := s.shareFS()
	if err != nil {
		s.writeStorageError(w, r, nil, "open share storage", "/", err)
		return
	}
	entry, err := fsys.Stat(grant.Path)
	if err != nil {
		WriteError(w, shareGone())
		return
	}
	if entry.IsDir {
		WriteError(w, shareGone())
		return
	}

	s.logShareAccess(r, "/s/[redacted]", grant)
	// The link id keeps one share's validator apart from another's, so a
	// browser that cached a file cannot answer for a different link to it.
	scope := "share|" + grant.ID + "|" + s.StorageDescription()
	// "View" and "Download" both point here; ?download=1 turns a PDF or image
	// into a saved file for the separate button on the landing page.
	forceDownload := r.URL.Query().Get("download") != ""
	s.serveFile(w, r, nil, fsys, entry, grant.Path, scope, forceDownload)
}

// shareFS returns a view over the whole storage root. The token path is fixed
// and never comes from the request, so the view has to reach it; confinement
// still lives in the storage layer.
func (s *Server) shareFS() (storage.FS, error) {
	root := s.ActiveStorage()
	if root == nil {
		return nil, Errorf(http.StatusServiceUnavailable, CodeInternal, "storage is not configured")
	}
	fsys, err := root.Scope("/")
	if err != nil {
		return nil, err
	}
	return fsys, nil
}

// writeShareError maps share package errors onto the public responses.
//
// An unknown, tampered, rotated or wrong-store token is one indistinguishable
// 404. An expired token is a 410: its signature already proved it was issued
// here, so telling the holder it expired reveals nothing new.
func (s *Server) writeShareError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, share.ErrExpired):
		WriteError(w, Errorf(http.StatusGone, CodeShareExpired, "this share link has expired"))
	case errors.Is(err, share.ErrInvalid), errors.Is(err, share.ErrWrongBackend):
		WriteError(w, Errorf(http.StatusNotFound, CodeNotFound, "share link not found"))
	default:
		WriteError(w, err)
	}
}

func shareGone() error {
	return Errorf(http.StatusNotFound, CodeShareGone, "this file is no longer available")
}

// logShareAccess records that a link was used. The URL carries the token, so
// the request path is redacted and the link is identified by its own id; a log
// holding a working credential would be a second way into the file.
func (s *Server) logShareAccess(r *http.Request, redactedPath string, grant *share.Grant) {
	fields := logger.RequestFieldsAt(r, redactedPath)
	fields["id"] = grant.ID
	fields["owner"] = grant.Owner
	fields["file"] = grant.FileName()
	s.Log.Info(logger.EventShareAccessed, "share link used", fields)
}

// ShareRoutes registers the authenticated creation endpoint and the public
// share endpoints. The landing page itself is registered by App, because it
// serves the interface.
func (s *Server) ShareRoutes(rt *router.Router) {
	rt.Post("/api/shares", s.write([]auth.Permission{auth.PermDownload}, s.CreateShare))
	rt.Get("/api/share/{token}", s.ShareInfo)
	rt.Get("/s/{token}/download", s.DownloadShare)
}
