package app

import (
	"strings"
	"testing"
)

// TestShareActionIsWired checks the path from a row action to a copied link.
// The frontend is only tested through the served source, so these assertions
// are what keep the modules connected.
func TestShareActionIsWired(t *testing.T) {
	actions := readAsset(t, "js/modules/row_actions.js")
	for _, want := range []string{`id: "share"`, `label: "Share"`, "canShare"} {
		if !strings.Contains(actions, want) {
			t.Errorf("row_actions.js is missing %q", want)
		}
	}

	browser := readAsset(t, "js/views/browser.js")
	for _, want := range []string{
		"api.createShare(entry.path)",
		"api.shareUrl(created.token)",
		"copyText(link)",
		"share: () => shareEntry(entry)",
	} {
		if !strings.Contains(browser, want) {
			t.Errorf("browser.js is missing %q", want)
		}
	}

	app := readAsset(t, "js/app.js")
	for _, want := range []string{
		"shareTokenFromLocation",
		"createShareView",
		"capabilities.sharing_enabled",
		"capabilities.sharing_allow_users",
	} {
		if !strings.Contains(app, want) {
			t.Errorf("app.js is missing %q", want)
		}
	}
}

// TestShareViewIsPublic checks the landing page never asks for a session and
// shows only what the server chose to publish.
func TestShareViewIsPublic(t *testing.T) {
	share := readAsset(t, "js/views/share.js")
	for _, want := range []string{
		"api.shareInfo(token)",
		"api.shareDownloadUrl(token)",
		"api.shareDownloadUrl(token, true)",
		`"Shared by {0}"`,
		`"This link has expired"`,
		`"This file is no longer available"`,
		`"This link is not available"`,
		`"This link expires on {0}"`,
	} {
		if !strings.Contains(share, want) {
			t.Errorf("share.js is missing %q", want)
		}
	}
	// The public page must not resolve a session: a recipient has none, and
	// asking would trigger the login flow on a valid link.
	if strings.Contains(share, "api.me") || strings.Contains(share, "currentUser") {
		t.Error("share.js resolves a session on the public page")
	}
}

func TestSharePageIsInTheDocument(t *testing.T) {
	index := readAsset(t, "index.html")
	for _, want := range []string{`css/share.css`, `id="share-view"`} {
		if !strings.Contains(index, want) {
			t.Errorf("index.html is missing %q", want)
		}
	}
}

func TestAdminSharingTabIsWired(t *testing.T) {
	admin := readAsset(t, "js/views/admin.js")
	for _, want := range []string{
		`["sharing", "Sharing"]`,
		"renderSharing",
		"syncOptions",
		"deletes the sharing key",
		"api.adminSharing()",
		"api.adminSaveSharing(",
		"api.adminRotateSharing()",
	} {
		if !strings.Contains(admin, want) {
			t.Errorf("admin.js is missing %q", want)
		}
	}
}
