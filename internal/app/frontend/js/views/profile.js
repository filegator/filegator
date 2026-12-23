/**
 * Profile panel: change your own password.
 */

import { api, ApiError } from "../modules/api.js";
import { create } from "../modules/dom.js";
import { dialogRoot } from "../modules/dialog.js";
import { t } from "../modules/i18n.js";

/**
 * Opens the change-password dialog.
 *
 * Resolves true when the password was changed.
 */
export async function openChangePassword() {
  const form = create("form", { className: "dialog" }, []);
  const error = create("p", { className: "form-error hidden" });

  const closeButton = create("button", {
    className: "dialog-close",
    text: "×",
    attrs: { type: "button", "aria-label": t("Cancel"), title: t("Cancel") },
  });
  form.append(
    create("div", { className: "dialog-header" }, [
      create("h2", { className: "dialog-title", text: t("Change password") }),
      closeButton,
    ])
  );

  const current = inputField(form, t("Current password"), "current-password");
  const next = inputField(form, t("New password"), "new-password");
  const confirm = inputField(form, t("Confirm new password"), "new-password");

  form.append(
    error,
    create("div", { className: "dialog-actions" }, [
      submitButton(t("Cancel"), "button"),
      submitButton(t("Save"), "button button-primary-solid", "submit"),
    ])
  );

  const root = dialogRoot();

  return new Promise((resolve) => {
    function close(result) {
      root.classList.add("hidden");
      root.onclick = null;
      root.replaceChildren();
      resolve(result);
    }

    function fail(message) {
      error.textContent = message;
      error.classList.remove("hidden");
    }

    form.addEventListener("submit", async (event) => {
      event.preventDefault();
      error.classList.add("hidden");

      if (!current.value) {
        fail(t("Current password is incorrect"));
        current.focus();
        return;
      }
      if (!next.value) {
        fail(t("New password"));
        next.focus();
        return;
      }
      if (next.value !== confirm.value) {
        fail(t("Passwords do not match"));
        confirm.focus();
        return;
      }

      try {
        await api.changePassword(current.value, next.value);
        close(true);
      } catch (err) {
        fail(err instanceof ApiError ? t(err.message) : t("Unknown error"));
      }
    });

    root.onkeydown = (event) => {
      if (event.key === "Escape") {
        event.preventDefault();
        close(false);
      }
    };
    root.onclick = (event) => {
      if (event.target === root) {
        close(false);
      }
    };
    closeButton.addEventListener("click", () => close(false));
    form.querySelectorAll(".button")[0].addEventListener("click", () => close(false));

    root.replaceChildren(form);
    root.classList.remove("hidden");
    current.focus();
  });
}

/**
 * Opens the two-factor authentication dialog.
 *
 * An account without MFA is offered QR setup and a code confirmation; an
 * account with MFA is offered disabling after entering its password. Resolves
 * the updated user when something changed, or null when cancelled.
 */
export async function openTwoFactor(user) {
  const form = create("form", { className: "dialog" }, []);
  const error = create("p", { className: "form-error hidden" });
  const body = create("div", {}, []);

  const closeButton = create("button", {
    className: "dialog-close",
    text: "×",
    attrs: { type: "button", "aria-label": t("Cancel"), title: t("Cancel") },
  });
  form.append(
    create("div", { className: "dialog-header" }, [
      create("h2", { className: "dialog-title", text: t("Two-factor authentication") }),
      closeButton,
    ]),
    body,
    error
  );

  const root = dialogRoot();

  return new Promise((resolve) => {
    let settled = false;

    function close(result) {
      settled = true;
      root.classList.add("hidden");
      root.onclick = null;
      root.onkeydown = null;
      root.replaceChildren();
      resolve(result);
    }

    function fail(message) {
      error.textContent = message;
      error.classList.remove("hidden");
    }

    closeButton.addEventListener("click", () => close(null));
    root.onkeydown = (event) => {
      if (event.key === "Escape") {
        event.preventDefault();
        close(null);
      }
    };
    root.onclick = (event) => {
      if (event.target === root) {
        close(null);
      }
    };

    if (user.mfa_enabled) {
      body.append(
        create("p", {
          className: "dialog-message",
          text: t("Two-factor authentication is enabled"),
        })
      );
      const password = inputField(body, t("Password"), "current-password");
      const cancel = create("button", {
        className: "button",
        text: t("Cancel"),
        attrs: { type: "button" },
      });
      cancel.addEventListener("click", () => close(null));
      const disable = create("button", {
        className: "button button-danger",
        text: t("Disable"),
        attrs: { type: "submit" },
      });
      body.append(
        create("p", {
          className: "admin-hint",
          text: t("Enter your password to turn it off"),
        }),
        create("div", { className: "dialog-actions" }, [cancel, disable])
      );
      form.addEventListener("submit", async (event) => {
        event.preventDefault();
        error.classList.add("hidden");
        if (!password.value) {
          fail(t("Enter your password to turn it off"));
          password.focus();
          return;
        }
        try {
          const updated = await api.mfaDisable(password.value);
          close(updated);
        } catch (err) {
          fail(err instanceof ApiError ? t(err.message) : t("Unknown error"));
        }
      });
    } else {
      const code = create("input", {
        className: "input",
        attrs: {
          type: "text",
          inputmode: "numeric",
          autocomplete: "one-time-code",
          maxlength: "6",
          spellcheck: "false",
        },
      });
      const submit = create("button", {
        className: "button button-primary-solid",
        text: t("Enable"),
        attrs: { type: "submit" },
      });
      const cancel = create("button", {
        className: "button",
        text: t("Cancel"),
        attrs: { type: "button" },
      });
      cancel.addEventListener("click", () => close(null));
      body.append(
        create("p", {
          className: "dialog-message",
          text: t("Scan the QR code with your authenticator app, or enter this secret manually"),
        }),
        create("div", { className: "mfa-qr" }),
        create("p", { className: "mfa-secret" }),
        create("label", { className: "field" }, [
          create("span", { className: "field-label", text: t("Authentication code") }),
          code,
        ]),
        create("div", { className: "dialog-actions" }, [cancel, submit])
      );
      // Shown once the server returns the pending secret, so the dialog opens
      // immediately and a network failure is reported inside it.
      api.mfaSetup()
        .then((setup) => {
          if (settled) {
            return;
          }
          body.querySelector(".mfa-qr").innerHTML = setup.qr_svg;
          body.querySelector(".mfa-secret").textContent = setup.secret;
          code.focus();
        })
        .catch((err) => {
          if (!settled) {
            fail(err instanceof ApiError ? t(err.message) : t("Unknown error"));
          }
        });
      form.addEventListener("submit", async (event) => {
        event.preventDefault();
        error.classList.add("hidden");
        const value = code.value.trim();
        if (!value) {
          fail(t("invalid authentication code"));
          code.focus();
          return;
        }
        try {
          const updated = await api.mfaEnable(value);
          close(updated);
        } catch (err) {
          fail(err instanceof ApiError ? t(err.message) : t("Unknown error"));
          code.value = "";
          code.focus();
        }
      });
    }

    root.replaceChildren(form);
    root.classList.remove("hidden");
  });
}

/** Adds a password input and returns it. */
function inputField(form, labelText, autocomplete) {
  const input = create("input", {
    className: "input",
    attrs: { type: "password", autocomplete, spellcheck: "false" },
  });
  form.append(
    create("label", { className: "field" }, [
      create("span", { className: "field-label", text: labelText }),
      input,
    ])
  );
  return input;
}

/** Creates a dialog button. */
function submitButton(label, className, type = "button") {
  return create("button", {
    className,
    text: label,
    attrs: { type },
  });
}

