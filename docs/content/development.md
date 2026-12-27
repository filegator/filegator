---
title: "Development"
weight: 60
---

## Requirements

- **Go** — the version in `go.mod`, which CI reads directly.
  Nothing else: no Node, no PHP, no build step for the frontend bundle.
- Dependencies are **vendored** (about 9 MB), so the build works offline.

## Layout

```
main.go                     flags, config load, start
internal/
  router/                   custom HTTP router with a base path
  config/                   config.json load/save/validate
  security/                 sessions, CSRF, IP lists, headers
  auth/                     shared user types; jsonfile/, ldap/, sql/
  storage/                  shared FS types; local/, sftp/, s3/
  api/                      user endpoints
    httpx/                  response envelope, error codes, session helper
    admin/                  /api/admin endpoints
  archiver/                 zip create/extract, zip-slip protection
  search/                   depth-first name search
  share/                    zero-state share-link tokens
  logger/                   JSON Lines event log
  app/                      wiring, routing, embedded frontend
    frontend/               HTML, CSS, ES modules, translations
  apidoc/                   generates the endpoint tables in api.md
  docsite/                  builds this documentation website
docs/
  content/                  the pages (Markdown)
  static/                   the bundled Liberation Sans font
repository/                 default storage root (runtime data)
```

The page directory follows the `internal/<feature>/<feature>.go` convention,
with a `_test.go` beside it. Backends that can be swapped live in a subpackage and
implement a shared interface, so handlers never import a concrete one.

## Commands

| Command | Does |
|---------|------|
| `make build` | Build `bin/filegator` |
| `make run` | Build and run (`ADDR=`, `CONFIG=`, `BASE_PATH=`) |
| `make watch` | Rebuild and restart on change |
| `make test` | `go test ./...` |
| `make lint` | `gofmt` check plus `go vet` |
| `make fmt` | Format everything |
| `make docs` | Regenerate the endpoint tables, then build the documentation website into `docs-site/` |
| `make docs-check` | Fail on a stale endpoint table or a broken docs link |
| `make clean` | Remove `bin/` |

The Makefile pins Go's cache, module cache, GOPATH and telemetry under
`/tmp/filegator-*`, so a build never writes into the checkout even when `HOME`
points at it. Running `go` **directly** can still create `./.cache`,
`./.config` and `./go`; all three are git-ignored.

## Running locally

The listener is `-addr`: TCP (`127.0.0.1:8080`) or a Unix socket
(`unix:/run/filegator/filegator.sock`), never both. A socket is created mode
`0660`; stale sockets are replaced, live sockets and regular files at the path
are refused. Requests over a socket come from the proxy's same peer address, so
reverse-proxy deployments must set `security.trusted_ip_header`.

When systemd socket activation passes `LISTEN_PID`/`LISTEN_FDS`, FileGator
serves the single inherited descriptor instead of binding `-addr`, then clears
those variables. The inherited fd is 3; more than one descriptor fails startup.
Socket permissions and cleanup are systemd's job in that mode; there is no idle
timeout yet.

```sh
make run
```

Then open <http://127.0.0.1:8080> and sign in as `admin` / `admin123`.

The first start creates `private/users.json` from the sample. Change the
password, or the server logs a warning at every start.

`make watch` starts the server as a background job, so it passes `-init`: bash
gives a background job no terminal on stdin, and the first-start question would
otherwise refuse to start on a fresh checkout. `make run` still asks, because it
runs in the foreground.

Under a subpath:

```sh
make run BASE_PATH=/browser
```

## Working on the container

The image is built with `docker buildx` directly — there is no `make` target for
it:

```sh
docker buildx build --load -t filegator/filegator:v8.x.x .
docker run --rm -p 127.0.0.1:8080:8080 -v filegator-data:/data filegator/filegator:v8.x.x
```

The `Dockerfile` is deliberately small: a `golang` builder with the **vendored**
modules and `GOPROXY=off`, then a pinned `alpine` that runs as an unprivileged
user (UID 65532). Things worth knowing while writing code:

- **The image has a shell**, so nothing is forbidden by it any more. Keep the
  server free of shelling out anyway: a command that is missing on a slim image
  fails only in production, and the binary should not depend on the base having
  it. Password reset runs `stty` when there is a terminal and reads stdin when
  there is not.
- **The installation is `/data`**, so its paths are `/data/private/...`.
- **The image runs as UID/GID 65532** — a bare numeric ID, no `passwd` entry, and
  cannot chown a mount from inside.
- **Sources are copied by name, never `COPY . .`**, so runtime state cannot reach a
  layer. A new top-level build input has to be added to that list.
- **The builder is `FROM --platform=$BUILDPLATFORM`** and cross-compiles with
  `GOOS`/`GOARCH` from `TARGETOS`/`TARGETARCH`, and the runtime stage has no
  `RUN` at all — only `COPY`. Either of those wrong means buildx runs a
  foreign-architecture command and fails with `exec /bin/sh: exec format error`
  on a host without qemu. No emulation is needed: Go cross-compiles, and the
  runtime just unpacks files.

A release is published by `.github/workflows/ci-dockerhub.yml` on every `v8*`
tag: one buildx job builds all five platforms and pushes
`filegator/filegator:<tag>` and the moving `filegator/filegator:v8`, plus
`filegator/filegator:latest` for a final release (a tag without `-`). The job
repeats `make lint`, `go test`, `make docs-check` and `make build` before
logging in, because a tag push does not run the Tests workflow and `needs`
cannot cross workflow files; a red tag publishes nothing.
The workflow has no QEMU setup step for the reason above; if
the Dockerfile ever gains a foreign-architecture `RUN`, that absence turns into
a real failure instead of being masked by emulation.

`.github/workflows/release.yml` runs on the same tags and publishes the
binaries themselves: one archive per target named
`filegator_<tag>_<os>_<platform>.tar.gz` (`.zip` on Windows) plus
`SHA256SUMS`, attached to the GitHub release. It covers the five Linux
platforms, macOS on amd64 and arm64, and Windows on amd64. It uses the tag trigger for the same reasons as the
Docker job, and because GitHub only runs `release`-triggered workflows from the
default branch. It runs the same lint, test and docs checks before building,
and waits for the release to exist before uploading, so publishing the tag and
the release in either order works.

Both release workflows write the pushed tag into `internal/version.Version`
before any check or build, then confirm it with
`TestVersionMatchesReleaseTag` and `FILEGATOR_RELEASE_TAG` set to the tag.
`version.go` is the development default (`dev`); it is not bumped for a release,
and a local build reports `dev`. The Docker build takes the same value as
`--build-arg VERSION`; omit it and the image reports `dev`.

`docs/content/docker.md` is the operator's page: volumes, ownership, a proxy in
front, and upgrading. Change it in the same commit as the `Dockerfile`.

## Tests

```sh
make test
```

Every package has `_test.go` files. API tests build a real server with
`httptest` and a temporary storage root, so they exercise routing, permissions,
CSRF and confinement together rather than in isolation. Fuzz targets cover path
and name normalization, archive entry targets, CSRF validation and share token
parsing; run them with `go test -fuzz=FuzzCleanPath ./internal/storage` (or the
other `Fuzz*` names). `.github/workflows/fuzz.yml` runs every target for 60
seconds daily and on manual dispatch.

The frontend has **no test runner and no Node**. It is covered by Go tests
only — the asset and module checks in `internal/app/app_test.go` and
`internal/app/modules_test.go`:

- Tests that fetch the page and assert every asset it references is actually
  served
- Assertions on the **served** JavaScript: each module responds, and the text it
  must contain (an `export function`, a class name) is present
- `TestModuleImportsResolve`, which walks every `.js` import and fails on a
  missing target or a bare specifier — the two mistakes no bundler is present
  to catch
- Checks that missing assets answer with the right content type, that `HEAD`
  works, and that the 404 body never repeats the requested path — the content
  type is chosen from that path, so echoing it would make an `.html` or `.svg`
  request a document written by the caller

Logic that deserves real tests is kept out of the DOM (see below) so it stays
reviewable, but it is exercised by reading the module rather than executing it.
Nothing in the toolchain runs JavaScript; the browser is the only runtime.

If a piece of logic genuinely needs to be executed in a test, the answer is to
make the Go side responsible for it, or to assert on its observable output over
HTTP — not to introduce a JavaScript runtime.

A nightly `govulncheck` scan (`.github/workflows/vuln.yml`, 04:17 UTC, plus
manual dispatch) checks the module graph against the Go vulnerability database
and fails on a vulnerability a call path can reach. Advisories appear against
code that is already committed, which is why it runs on a schedule rather than
on a pull request. It is the one CI job that reaches the network: govulncheck
resolves its own tool and the module graph, so `GOFLAGS` is cleared and
`GOPROXY` points at the public proxy for that job only.

Dependabot (`.github/dependabot.yml`) opens one grouped Go dependency pull
request per day. It updates `go.mod`, `go.sum` and `vendor/` together, so the
pull request builds offline like any other, and the Tests workflow runs on it.
A second grouped pull request covers the `golang` and `alpine` base images in
the `Dockerfile`; it proposes pinned versions, never `latest`. It never merges:
review it like a hand-written change. Security updates are turned on in the
repository's code security settings and are separate from the version updates
configured there. Workflows pin Actions to commit SHAs with a `# vN` comment and
are bumped by hand when needed; `govulncheck@latest` stays deliberately floating
so the nightly scan follows the current vulnerability database.

## Frontend conventions

- **ES modules only**, no framework, no bundler. `js/app.js` is the entry point.
- `js/modules/` holds reusable logic, `js/views/` one file per screen.
- **Keep logic out of the DOM** where you can. `upload.js` is a queue with no
  DOM access and `upload_panel.js` renders it; that split is why upload
  behaviour can be tested at all.
- **Every URL goes through `api.url()`.** Never write `/api/...` directly: the
  app can be mounted under a prefix, and `url()` is the only place that knows.
- Dialogs are built from `dialogRoot()` / `openDialog()` so they behave the same
  way everywhere: × button, Escape, and backdrop tap all dismiss.
- The layout is **mobile-first**. The file table becomes cards below 560px, touch
  targets are at least 44px, and inputs are 16px so iOS does not zoom.
- **The administration area is English only** (decision 2026-10-27): its labels
  are plain English strings in `views/admin.js`, not `t()` keys, and it has no
  entries in `translations/`. The file browser and the login screen are
  translated.
- **Translations are words, not layout.** Every visible string a user sees goes
  through `t("...")`, and `english.json` is the key set: a new string is added
  there and translated in every language file in the same change. Do not put arrows or
  other directional punctuation in a translated string — the back arrow in the
  administration area is a `<span>` beside `t("Back")`, because a left arrow is
  wrong in a right-to-left language. `internal/app/translations_test.go` fails
  when a file's keys differ from English, when a `t("...")` call names a key
  English does not have, or when a translation drops a `{0}` placeholder.

## Configuration and first start

`config.json` is optional: a missing file means built-in defaults. On a
writable folder it is created on the first start, because it carries the session
key, and it is replaced atomically on every save. A folder that does not exist
yet counts as writable when it can be created, so a binary started in an empty
directory works on the first run. A save that cannot be persisted is **refused**
(`409`, code `read_only_config`): the change applies to the running server, but
the caller is told it will not survive a restart, and `Store.Why()` names the
cause instead of only saying "read-only".

**Saved security settings apply to the running server.** Saving the IP lists,
trusted header, lockout or session lifetime rebuilds the live objects
(`api.Server.ApplySecuritySettings`): the IP filter swaps atomically, the
lockout keeps its recorded failures, and a new session lifetime affects cookies
issued afterwards. `secure_cookies` is the exception — cookie flags are built
at startup, so the UI and docs say a restart is needed.

**The local free-space guard is a filesystem limit, not a per-user quota.**
`storage.min_free_percent` (default `10`, `0` disables) refuses uploads, new
files, saves, copies, zip and unzip while the disk holding the local storage
root is below that percentage. The size of an upload, save, zip or unzip is
reserved before it starts where known; copy enforces the allowance during its
own tree walk rather than measuring the tree first. A write budget stops an
unknown size from crossing the reserve; rename, move, delete, chmod and mkdir
stay available for recovery. A probe failure allows the write, because the
operating system still refuses a genuinely full disk and a broken probe must not
make the file manager read-only. The setting is on **Admin → Files**.

**Inline downloads revalidate; attachments are never cached.**
`/api/files/batch` and non-inline `/api/files/download` responses send
`Cache-Control: no-store`; a file replaced at the same path must be fetched
again rather than shown from a cache. An inline response — a PDF, image, video,
or anything listed in `download_inline` — sends `private, no-cache` with a weak
`ETag` and `Last-Modified`. The browser may keep the body, but it must ask
before every reuse: an unchanged file answers `304`, and a replaced file answers
`200` with the new bytes. `private` keeps an authenticated body out of shared
proxies, and `Vary: Cookie` keeps a private cache from reusing one session's
copy for another. There is no cache lifetime to configure: a `max-age` window
would show stale content for its duration. The validator is metadata-based
(S3's object ETag, otherwise size and modification time) and scoped to the
authenticated user and storage backend, because the URL is the same for every
user and a browser's private cache is not keyed by session. It is deliberately
not a content hash: that would read the whole file on every request.

**Framing follows `security.frame_ancestors`.** The interface CSP's
`frame-ancestors` comes from that setting (default `'self'`), also editable in
**Admin → Security**. When it allows another origin the default
`X-Frame-Options` is omitted, because that header cannot express a list;
`'none'` sends `DENY`, and an explicit `X-Frame-Options` in `security.headers`
wins.

**There is no `config.json.sample`**, though there is a `users.json.sample`.
A sample would carry a session key identical on every install, or become a
second description of the defaults that drifts. The reference is the
**Complete example** block in `docs/content/configuration.md`, and
`internal/config/example_test.go` keeps it equal to `config.Default()` in both
directions — a new default must be added there in the same change. The options
inside `sftp`, `s3`, `ldap` and `sql` are exempt from that check because their
own pages document them; the example still has to name each backend.

A first start logs what it created — the configuration file, the storage folder,
the users file copied from the sample — and logs warnings for the cases it could
not resolve: a read-only configuration, a users file that cannot be created.
Warm starts log no creation lines. The administrator notice bar is reserved for
current status such as the default password and a read-only configuration or
users file, not for startup history.

The first start is a **decision**: the binary asks before creating anything, and
`-init` creates without asking. Answering no, or having no terminal and no
`-init`, means it does not start at all. `app.ResolveInit` holds the rule and is
tested without a terminal.

## Archives

`internal/archiver` supports `.zip`, `.tar`, `.tar.gz`/`.tgz` and single-file
`.gz`, chosen by the requested archive name. A folder or multi-entry request
named `.gz` becomes `.tar.gz`. Extraction validates entry paths and rejects
symlinks, hard links and device entries.

## Adding a storage backend

Implement `storage.Storage` (`Scope`, `EnsureDir`, `Description`,
`Capabilities`) and the `storage.FS` it returns. Map the backend's errors onto
the shared sentinels (`ErrNotFound`, `ErrPermission`, `ErrExists`, …) so
handlers respond identically. Confinement must be enforced **in the backend**,
not in the HTTP layer.

`Capabilities` decides what the UI hides: no `Chmod` means no permission action,
no `ServerBrowse` means no host folder picker. A backend with a filesystem can
implement `storage.SpaceReporter` and report `FreeSpace: true`; the local
backend does on Linux, macOS, Windows, FreeBSD, DragonFly and OpenBSD, and
reports it unavailable on NetBSD where Go's `syscall` has no statfs wrapper; the
free-space guard applies only to a backend that reports it. SFTP and S3 do not
report free space in this release.

## Adding an auth provider

Implement `auth.Provider`. Unsupported operations return `auth.ErrUnsupported`,
and `Capabilities` tells the admin UI which actions to hide — that is how LDAP
disables user management without a special case in the handlers.

`SetPassword` and `ChangePassword` change only the stored password. Never
implement a password change by reading a user and writing it back through
`Update`: that stamps stale role, home and permission fields over a concurrent
administrator edit. `ChangePassword` verifies the current password and writes
the new one atomically, so a concurrent administrator reset is not overwritten.

`SessionFingerprint` must change whenever something that matters to
authorisation changes, so existing sessions are invalidated.

TOTP two-factor authentication is an optional `auth.MFA` interface next to
`Provider`, with `Caps.MFA`, so providers that cannot store secrets keep
compiling and stay password-only. The users file provider stores the secret in
clear in `users.json` (0600); the SQL provider stores it in the optional
`totp_secret`, `totp_enabled` and `totp_last_step` columns of the users table.
A table without those columns still verifies and works with `Caps.MFA` false;
the columns are probed at provider open, never migrated by the app. Both mix
the secret into `SessionFingerprint` only while enabled, so upgrading does not
sign anyone out and enabling, disabling or clearing ends the account's
sessions. LDAP does not implement it. A new store implementation must keep the
replay guard: `ConsumeMFAStep` accepts a time step once and `EnableMFA` records
the confirmation step atomically with the state change. The policy
(`config.MFA.Policy`, a three-way `disabled`/`admins`/`users` setting on
**Admin → Auth**, shown for the users file and SQL providers) decides who may
enrol; `"disabled"` is the default and never requires a code. There are no
recovery codes: an administrator clears from the user dialog, and
`-reset-admin-mfa <user>` clears from the shell for JSON and SQL. QR rendering
lives in `internal/qr` (standard library only, byte mode, level M, versions
1–10).

## Working rules and history

The rules for working on the code — guidelines, conventions and the reasons
behind them — live in `AGENTS.md` for contributors. It holds the rules in force
only: a decision is folded into the section it governs rather than kept in a
log, so there is nothing to read past.

**Everything that differs from FileGator 7 — what carries over, what is new and
what is deliberately missing — lives on one page,
[Upgrading and what's new]({{< ref "upgrading.md" >}}).** A behaviour that
changes in a later release updates that page too, in the same change, so there
is exactly one place where a reader can compare versions.

The feature pages elsewhere in these docs describe FileGator 8 as it is, without
history: how a setting works today, not what it replaced.

## Documentation

Docs are Markdown in `docs/content/`; `.md` files are the source of truth and
the site is generated, never edited by hand.

| Command | Does |
|---------|------|
| `make docs` | Regenerate the endpoint tables in `api.md`, then build the site into `docs-site/` |
| `make docs-serve` | Build the site and serve it on <http://127.0.0.1:8099> |
| `make docs-check` | Fail on a stale endpoint table, a broken link or a missing anchor |

These are three intentions, not four: **preview** (`docs-serve`), **publish**
(`docs`), and **verify** (`docs-check`, which is what CI runs). `docs` is the
one that regenerates the endpoint tables first, so a built site never shows a
table belonging to a previous version of the router.

`docs-serve` builds once and then serves `docs-site/`; it does not watch. After
editing a page, stop it and run it again.

The site is built by **`internal/docsite`**, in Go: no Hugo, no Node, no theme
to install. A page starts with a small front matter block (`title`, `weight`)
and the body is the Markdown subset in `internal/docsite/markdown.go` —
headings, paragraphs, fenced code, tables, quotes, nested lists, links, bold and
italics. A construct it does not know is printed as written rather than
dropped, and `docs-check` is what catches that before a reader does.

Two rules keep the docs honest:

- **the endpoint tables in `api.md` are generated** from the router
  (`internal/apidoc`), so a new endpoint cannot be missing from the page;
- **every link and anchor is checked** by `docs-check`, this includes links
  between pages and links to a section on the same page. The checker is
  `internal/docsite`'s `verify`, and it has its own tests: an earlier version
  resolved same-page anchors against the home page and reported nothing.

The site is published by `.github/workflows/docs.yml` on every push to `main`.
It runs `docs-check`, builds with `make docs`, adds `.nojekyll` and a `CNAME`
for `docs.filegator.io`, then force-pushes the result to the `gh-pages` branch,
which GitHub Pages serves (Settings → Pages → Deploy from a branch). The branch
holds exactly the built site, so a page deleted from `docs/content/` does not
linger there. An unchanged build adds no commit. Publishing is a plain
`git push` with the workflow token: no third-party action is involved, and the
job needs `contents: write`.
