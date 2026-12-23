---
title: "Security hardening and limits"
weight: 36
---

This page is the operator's security checklist and the list of things FileGator
does **not** provide. `SECURITY.md` in the repository describes the threat model
and reporting process. Read both before exposing an instance to a business
network.

## Trust model in one paragraph

The **administrator is fully trusted**: an administrator session — including
one created by an SSO application through `admin_usernames` — can create
permanent administrator accounts, set passwords, and change authentication,
storage and security settings. A **user** is confined to their home folder by
the storage backend and may only do what their permissions allow. The **guest**
is anonymous and read-only. **Share links** are bearer credentials: anyone
holding one can download the file until it expires or the sharing key is
rotated.

## Hardening checklist before business use

### Network and transport

- Run FileGator behind a TLS-terminating reverse proxy (nginx, Caddy, Traefik).
  The binary has no built-in TLS. Listen on loopback or a Unix socket, not a
  public interface.
- Set `security.secure_cookies` to `true` **and restart**: the session and CSRF
  cookie flags are built at startup.
- Set `security.trusted_ip_header` only when the origin is unreachable except
  through the proxy (firewall the port or use the proxy's authenticated origin
  feature), and prefer a header the proxy overwrites such as
  `CF-Connecting-IP`/`X-Real-IP` over `X-Forwarded-For`. Otherwise a direct
  client can spoof it and bypass IP lists and the login lockout.
- If the instance is on the public internet, put MFA at the identity
  provider/reverse-proxy layer (for example Authentik, oauth2-proxy or an SSO
  gateway). FileGator has no built-in MFA/2FA.

### Accounts and authentication

- Change the shipped `admin` / `admin123` password immediately, or seed it
  before first start with `FILEGATOR_ADMIN_PASSWORD`.
- There is **no password policy** in the API or UI beyond "not empty" and
  bcrypt's 72-byte maximum. Enforce password strength in your identity provider
  or operating procedure.
- Keep admin accounts few; use ordinary users with explicit permissions for
  day-to-day work.
- Disable guest access unless it is intentional (clear the guest permissions).
- Prefer LDAP/SQL/SSO for centralised account lifecycle. If using LDAP, set a
  service bind account and use TLS (`ldaps://`) where available; without a bind
  DN the search runs anonymously if the directory allows it. LDAP/SQL user
  caches delay changes by `user_cache_ttl` seconds.
- For SSO, keep secrets at least 32 characters, use short ticket lifetimes, and
  keep `admin_usernames` empty unless the application should have full
  administrator control. Review `sso.md` for the ticket-expiry cap and the
  per-process replay-cache caveat.

### Storage and filesystem

- Run as a dedicated, unprivileged OS user; give it write access only to the
  storage root and `private/`.
- Keep managed storage roots free of symlinks placed from outside. FileGator
  cannot create symlinks, and local/SFTP operations reject links that resolve
  outside the home or root, but external links are still discouraged.
- The local free-space guard (`storage.min_free_percent`) is a filesystem
  safety margin, **not a per-user quota**. SFTP and S3 have no free-space guard.
  Use filesystem quotas or separate volumes if you need per-user limits.
- Temporary disk use is separate from the storage free-space guard: `Zip` writes
  an archive to `os.TempDir()` with no configured size cap, `Unzip` reads up to
  2 GiB there, and S3 uploads spool up to the 5 GiB single-PUT limit. Multipart
  upload parsing can also spill large parts to the temp directory. Put the
  service's temp directory on a monitored volume with enough space; do not rely
  on the storage-disk reserve to protect `/tmp`.
- Back up `private/` (configuration, users, session and sharing keys) securely.
  Restoring an old `config.json` restores its sharing key and can revive share
  links from that period until their expiry.

### Sharing and access without accounts

- Sharing is off by default. Keep it off if public links are not needed.
- When enabled, set a short lifetime, restrict creation to administrators when
  appropriate, and rotate the sharing key when offboarding someone.
- Links are bearer credentials: no per-link revocation and no list of active
  links exist. Deleting the owner or removing their permissions does not revoke
  existing links; rotate the key to revoke all of them.
- Public share pages are served with `no-store`, `noindex` and `no-referrer`;
  tokens are not logged, including blocked requests to `/s/` and
  `/api/share/`.

### Logging and monitoring

- The event log records sign-ins, changes, refusals, IP addresses, usernames
  and file paths. Enable it (`logging.enabled`) and collect it to a central,
  access-controlled sink. Log files are created `0600`, and rotation keeps one
  previous file.
- The event log is not tamper-evident against the server process/OS user;
  forward it promptly if audit integrity matters.
- Alert on repeated `auth.login_failed`, `security.ip_blocked`,
  `security.csrf_failed` and storage errors.

### Updates, dependencies and CI

- Dependencies are vendored and builds run offline (`-mod=vendor`,
  `GOPROXY=off`). Review dependency updates before merging.
- CI runs tests, lint, docs checks and a nightly `govulncheck`. GitHub Actions
  are pinned to commit SHAs with a `# vN` comment; bump them by hand when
  needed. `govulncheck@latest` remains intentionally floating so the nightly
  scan follows the current vulnerability database.
- Review `upgrading.md` before major upgrades; test restores and upgrades in a
  staging copy.

## Known limitations

These are current product limits, not deployment mistakes:

- **No built-in TLS, MFA/2FA, password policy, or self-service account
  recovery.** Use a reverse proxy / identity provider and operational controls.
- **No server-side session store.** Logout clears the cookie but does not
  revoke a copied session cookie. A password, role, home-folder or permission
  change invalidates the account's sessions (after provider cache expiry); with
  JSON users this is immediate. Rotating `security.session_key` ends every
  session. `secure_cookies` changes need a restart.
- **No per-user quotas, upload rate limits, or search/folder-size concurrency
  limits.** Search and folder-size walks are capped at 30 seconds each but can
  be started concurrently.
- **No antivirus/content scanning, DLP, encryption at rest, file versioning or
  trash.** Deletion is permanent; protect the underlying volume accordingly.
- **CSRF uses a signed, session-bound double-submit cookie** that is rotated at
  login and cleared on logout. Tokens are also signed with `security.session_key`,
  so rotating that key invalidates outstanding CSRF tokens (they are reissued by
  `GET /api/auth/me` on the next page load).
- **SSO replay protection is per-process and in memory**, so a restart or
  another replica can replay a captured ticket within its lifetime; the signed
  `exp` is capped at the application's configured `expiry`; see `sso.md`.
- **LDAP session fingerprints include directory timestamps/state attributes**;
  some directories change them on failed binds or metadata updates, which can
  log users out once the cache refreshes.
- **The administrator role has no capability split.** There is no limited-admin
  role: an administrator can create admins and change auth/storage settings.
- **Symlinks placed in managed storage from outside are unsupported.** Keep
  storage roots clean and review existing links before pointing FileGator at an
  existing tree.
- **No independent third-party security audit or certification is claimed.**

For regulated or hostile multi-tenant environments, combine FileGator with an
external IdP/MFA proxy, WAF/network controls, filesystem quotas, endpoint
malware scanning, centralised immutable logging, and a patch cadence that
covers both the binary and its dependencies.
