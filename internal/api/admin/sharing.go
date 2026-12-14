package admin

import (
	"errors"
	"net/http"
	"strings"

	"github.com/filegator/filegator/internal/api/httpx"
	"github.com/filegator/filegator/internal/config"
	"github.com/filegator/filegator/internal/logger"
	"github.com/filegator/filegator/internal/router"
	"github.com/filegator/filegator/internal/security"
	"github.com/filegator/filegator/internal/share"
)

// SharingView is the shape of GET /api/admin/sharing. The key itself is never
// returned, only a fingerprint an administrator can use to tell one key from
// the next after a rotation.
type SharingView struct {
	Enabled        bool   `json:"enabled"`
	AllowUsers     bool   `json:"allow_users"`
	Lifetime       int    `json:"lifetime"`
	KeyFingerprint string `json:"key_fingerprint"`
}

// SharingRequest changes the sharing settings. Every field is a pointer so an
// absent field keeps its stored value; the admin page sends all three.
type SharingRequest struct {
	Enabled    *bool `json:"enabled"`
	AllowUsers *bool `json:"allow_users"`
	Lifetime   *int  `json:"lifetime"`
}

func sharingView(cfg config.Config) SharingView {
	fingerprint := ""
	if key, err := cfg.SharingKeyBytes(); err == nil && len(key) > 0 {
		fingerprint = share.KeyFingerprint(key)
	}
	return SharingView{
		Enabled:        cfg.Sharing.Enabled,
		AllowUsers:     cfg.Sharing.AllowUsers,
		Lifetime:       cfg.Sharing.Lifetime,
		KeyFingerprint: fingerprint,
	}
}

// GetSharing handles GET /api/admin/sharing.
func (h *Handler) GetSharing(w http.ResponseWriter, r *http.Request, _ router.Params) {
	httpx.WriteJSON(w, http.StatusOK, sharingView(h.Core.Config.Get()))
}

// SetSharing handles POST /api/admin/sharing.
//
// Turning sharing on generates a key if there is none; turning it off clears
// the key on purpose, so a later re-enable cannot revive links that were
// already handed out.
func (h *Handler) SetSharing(w http.ResponseWriter, r *http.Request, _ router.Params) {
	var req SharingRequest
	if err := httpx.DecodeJSON(w, r, &req, httpx.MaxJSONBody); err != nil {
		httpx.WriteError(w, err)
		return
	}

	disabled := false
	err := h.Core.Config.Update(func(c *config.Config) error {
		if req.Enabled != nil {
			switch {
			case *req.Enabled && !c.Sharing.Enabled:
				if strings.TrimSpace(c.Sharing.Key) == "" {
					key, err := security.CreateKeyHex()
					if err != nil {
						return err
					}
					c.Sharing.Key = key
				}
			case !*req.Enabled:
				if c.Sharing.Enabled {
					disabled = true
				}
				c.Sharing.Key = ""
			}
			c.Sharing.Enabled = *req.Enabled
		}
		if req.AllowUsers != nil {
			c.Sharing.AllowUsers = *req.AllowUsers
		}
		if req.Lifetime != nil {
			c.Sharing.Lifetime = *req.Lifetime
		}
		return nil
	})
	if err != nil && !errors.Is(err, config.ErrReadOnly) {
		httpx.WriteError(w, mapConfigError(err))
		return
	}

	// The in-memory configuration may have changed even when the save failed,
	// so rebuild before reporting either outcome.
	if reloadErr := h.Core.ReloadShareManager(); reloadErr != nil {
		httpx.WriteError(w, reloadErr)
		return
	}

	if disabled {
		h.Core.LogAdmin(r, logger.EventShareDisabled, "sharing disabled, key cleared", nil)
	}
	if errors.Is(err, config.ErrReadOnly) {
		h.Core.LogAdmin(r, logger.EventShareSettings, "sharing settings applied but not saved",
			logger.Fields{"read_only": true})
		httpx.WriteError(w, httpx.Errorf(http.StatusConflict, httpx.CodeReadOnlyConfig,
			"the sharing settings were applied for this session but could not be saved: "+readOnlyReason(h.Core.Config)))
		return
	}

	h.Core.LogAdmin(r, logger.EventShareSettings, "sharing settings saved", logger.Fields{
		"enabled":     h.Core.Config.Get().Sharing.Enabled,
		"allow_users": h.Core.Config.Get().Sharing.AllowUsers,
	})
	httpx.WriteJSON(w, http.StatusOK, sharingView(h.Core.Config.Get()))
}

// RotateSharingKey handles POST /api/admin/sharing/rotate.
//
// Rotation is the only way to revoke a link in this model: every token sealed
// with the old key stops opening. It deliberately leaves the session key
// alone, so nobody is signed out.
func (h *Handler) RotateSharingKey(w http.ResponseWriter, r *http.Request, _ router.Params) {
	if !h.Core.Config.Get().Sharing.Enabled {
		httpx.WriteError(w, httpx.Errorf(http.StatusBadRequest, httpx.CodeBadRequest, "sharing is disabled"))
		return
	}
	key, err := security.CreateKeyHex()
	if err != nil {
		httpx.WriteError(w, err)
		return
	}
	err = h.Core.Config.Update(func(c *config.Config) error {
		c.Sharing.Key = key
		return nil
	})
	if err != nil && !errors.Is(err, config.ErrReadOnly) {
		httpx.WriteError(w, mapConfigError(err))
		return
	}
	if reloadErr := h.Core.ReloadShareManager(); reloadErr != nil {
		httpx.WriteError(w, reloadErr)
		return
	}
	if errors.Is(err, config.ErrReadOnly) {
		h.Core.LogAdmin(r, logger.EventShareRotated, "sharing key rotated but not saved",
			logger.Fields{"read_only": true})
		httpx.WriteError(w, httpx.Errorf(http.StatusConflict, httpx.CodeReadOnlyConfig,
			"the sharing key was rotated for this session but could not be saved: "+readOnlyReason(h.Core.Config)))
		return
	}
	h.Core.LogAdmin(r, logger.EventShareRotated, "sharing key rotated; every existing link is now invalid", nil)
	httpx.WriteJSON(w, http.StatusOK, sharingView(h.Core.Config.Get()))
}
