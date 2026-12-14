/**
 * The public share landing page.
 *
 * It is shown by app.js when the URL is /s/<token>, before any session is
 * resolved: the token is the authorisation, and a recipient does not need an
 * account. Only the file name, size, time, expiry and the sharer's display
 * name are rendered; the storage path and login name stay on the server.
 */

import { api, ApiError } from "../modules/api.js";
import { clear, create, el } from "../modules/dom.js";
import { formatDate } from "../modules/datetime.js";
import { formatSize } from "../modules/format.js";
import { t } from "../modules/i18n.js";
import { applyAppName, applyLogo } from "../modules/logo.js";

/**
 * Builds the view and returns its loader.
 *
 * options:
 *   token      - the share token from the URL
 *   appName    - branding, shown when the sharer has no display name
 *   logos      - { light, dark } from the public configuration
 *   dateFormat - the administrator's moment.js pattern
 */
export function createShareView({ token, appName, logos, dateFormat }) {
  const view = el("share-view");
  clear(view);

  const card = create("div", { className: "share-card" }, [
    create("img", { className: "share-logo logo-light", attrs: { id: "share-logo-light", alt: "" } }),
    create("img", { className: "share-logo logo-dark", attrs: { id: "share-logo-dark", alt: "" } }),
    create("div", { className: "share-name app-name", attrs: { id: "share-name" } }),
  ]);
  const body = create("div", { className: "share-body" });
  card.append(body);
  view.append(card);

  applyLogo("share-logo", logos.light, logos.dark, "");
  applyAppName("share-name", appName, !logos.light);

  function error(message) {
    clear(body);
    body.append(create("p", { className: "share-error", text: message }));
  }

  function render(meta) {
    clear(body);

    // The sharer's display name is a snapshot carried in the token, not a live
    // lookup: the page should not imply the account is still active.
    const title = meta.shared_by
      ? t("Shared by {0}", meta.shared_by)
      : appName || "";
    if (title) {
      body.append(create("p", { className: "share-from", text: title }));
    }

    body.append(
      create("h1", { className: "share-file", text: meta.name }),
      create("p", {
        className: "share-meta",
        text: [formatSize(meta.size), formatDate(meta.modified, dateFormat)]
          .filter(Boolean)
          .join(" · "),
      }),
      create("p", {
        className: "share-expiry",
        text: t("This link expires on {0}", formatDate(meta.expires_at, dateFormat)),
      })
    );

    // An inline type gets both choices: View opens it in the tab, Download
    // saves it. Without the second button the only way to keep a PDF or photo
    // would be the browser's own save command.
    if (meta.inline) {
      body.append(
        create("a", {
          className: "button button-primary-solid share-download",
          text: t("View"),
          attrs: { href: api.shareDownloadUrl(token) },
        }),
        create("a", {
          className: "button share-download share-download-secondary",
          text: t("Download"),
          attrs: { href: api.shareDownloadUrl(token, true) },
        })
      );
      return;
    }

    body.append(
      create("a", {
        className: "button button-primary-solid share-download",
        // Download is for the server's disposition to decide: inline types
        // open, the rest is saved.
        text: t("Download"),
        attrs: { href: api.shareDownloadUrl(token) },
      })
    );
  }

  async function load() {
    clear(body);
    body.append(create("p", { className: "share-loading", text: t("Loading…") }));
    view.classList.remove("hidden");

    try {
      render(await api.shareInfo(token));
    } catch (err) {
      if (err instanceof ApiError && (err.status === 410 || err.code === "share_expired")) {
        error(t("This link has expired"));
      } else if (err instanceof ApiError && err.code === "share_gone") {
        error(t("This file is no longer available"));
      } else {
        error(t("This link is not available"));
      }
    }
  }

  return { load };
}
