// Package app wires configuration, routing and the embedded frontend into a
// ready-to-run HTTP server.
package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/filegator/filegator/internal/api"
	"github.com/filegator/filegator/internal/config"
	"github.com/filegator/filegator/internal/logger"
	"github.com/filegator/filegator/internal/router"
	"github.com/filegator/filegator/internal/security"
	"github.com/filegator/filegator/internal/sso"
)

// App holds the long-lived application state.
type App struct {
	config *config.Store
	// ctx is cancelled by Close, stopping background sweeps.
	ctx    context.Context
	cancel context.CancelFunc
	router *router.Router
	// frontend is the filesystem the interface is served from: the embedded
	// copy, or frontend_dir when configured.
	frontend fs.FS
	static   *staticServer
	// source names where the interface came from, for the startup log.
	source string
	// staleFrontend is the version of a custom interface built for a different
	// release than this binary, or "".
	staleFrontend string
	api           *api.Server
	// log records security-relevant events; it may be nil when logging is
	// disabled or the file could not be opened.
	log *logger.Logger
	// logLevel is the level the logger was built with, so a settings change
	// only rebuilds the logger when the level actually differs.
	logLevel atomic.Value
}

// New builds an application from a configuration store.
//
// basePath is the URL prefix the app is served under, such as "/browser"; ""
// or "/" means the site root. It comes from the command line rather than the
// configuration because it describes how the process was started, not how the
// application is set up.
func New(cfg *config.Store, basePath string) (*App, error) {
	// Refuse a configuration the admin API would not save. Load only parses
	// the file, so without this check a hand-edited empty storage root would
	// make the working directory the repository and a short session key could
	// be brute-forced. The reset and list-admins commands deliberately do not
	// go through New, so they still work on a file the server rejects.
	current := cfg.Get()
	if err := current.Validate(); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancel(context.Background())
	frontend, source, staleVersion, err := resolveFrontend(cfg)
	if err != nil {
		cancel()
		return nil, err
	}
	a := &App{
		config:        cfg,
		router:        router.New(),
		frontend:      frontend,
		static:        newStaticServer(frontend),
		source:        source,
		staleFrontend: staleVersion,
		ctx:           ctx,
		cancel:        cancel,
	}
	a.router.SetBasePath(router.NormalizeBasePath(basePath))
	if err := a.initAPI(); err != nil {
		cancel()
		return nil, err
	}
	a.routes()
	return a, nil
}

// initAPI constructs the API server and its dependencies.
func (a *App) initAPI() error {
	cfg := a.config.Get()

	// Generate and persist a session key on first start so sessions survive
	// restarts.
	if cfg.Security.SessionKey == "" {
		key, err := security.CreateKeyHex()
		if err != nil {
			return err
		}
		// A missing config file is written for the first time here, carrying
		// the session key every later restart needs to keep sessions valid.
		hadFile := fileExists(a.config.Path())
		// Persist the key on the store that is actually in use: a -base-path
		// run hands the app a derived store, and writing through the original
		// would save the wrong base path (or, on a fresh install, none at all).
		if err := a.config.Update(func(c *config.Config) error {
			if c.Security.SessionKey == "" {
				c.Security.SessionKey = key
			}
			return nil
		}); err != nil {
			if !errors.Is(err, config.ErrReadOnly) {
				return err
			}
			// The key stays in memory: sessions work but do not survive a
			// restart. The reason matters: "read-only" alone sent operators
			// looking for a read-only mount when the folder simply could not
			// be created.
			log.Printf("warning: cannot save the session key in %s: %s; sessions will not survive a restart",
				a.config.Path(), readOnlyReason(a.config))
		} else if !hadFile {
			log.Printf("created %s with a new session key", a.config.Path())
		}
		cfg = a.config.Get()
	}
	if cfg.Security.SessionKey == "" {
		// Read-only session key generation failed earlier; fall back to an
		// ephemeral key so the server can still run.
		key, err := security.CreateKeyHex()
		if err != nil {
			return err
		}
		cfg.Security.SessionKey = key
	}

	// Share links are sealed with their own key, generated the first time
	// sharing is enabled. It is separate from the session key so rotating links
	// does not end every session.
	if cfg.Sharing.Enabled && strings.TrimSpace(cfg.Sharing.Key) == "" {
		sharingKey, err := security.CreateKeyHex()
		if err != nil {
			return err
		}
		if err := a.config.Update(func(c *config.Config) error {
			if strings.TrimSpace(c.Sharing.Key) == "" {
				c.Sharing.Key = sharingKey
			}
			return nil
		}); err != nil {
			if !errors.Is(err, config.ErrReadOnly) {
				return err
			}
			// The key stays in memory, so links work for this run but cannot
			// be verified after a restart.
			log.Printf("warning: cannot save the sharing key in %s: %s; share links will not survive a restart",
				a.config.Path(), readOnlyReason(a.config))
		}
		cfg = a.config.Get()
	}

	key, err := security.ParseKeyHex(cfg.Security.SessionKey)
	if err != nil {
		return err
	}
	sessions, err := security.NewSessions(
		key,
		time.Duration(cfg.Security.SessionTTL)*time.Second,
		cfg.Security.SecureCookies,
	)
	if err != nil {
		return err
	}
	// Cookies follow the mount point so they are not sent to other apps on the
	// same domain, and so a sibling app cannot read them.
	basePath := a.router.BasePath()
	sessions.SetPath(basePath)

	ipFilter, err := security.NewIPFilter(
		cfg.Security.IPAllowlist,
		cfg.Security.IPDenylist,
		cfg.Security.TrustedIPHeader,
	)
	if err != nil {
		return err
	}
	root, err := openStorage(cfg.Storage)
	if err != nil {
		return err
	}

	users, err := openAuth(cfg.Auth)
	if err != nil {
		return err
	}

	a.api = &api.Server{
		Config:   a.config,
		Sessions: sessions,
		CSRF:     newCSRF(cfg.Security.SecureCookies, basePath, key),
		Lockout:  security.NewLockout(cfg.LockoutAttempts, time.Duration(cfg.LockoutTimeout)*time.Second),
		IPFilter: ipFilter,
	}
	a.api.SetUsers(users)
	// Signed handoffs from other applications. The endpoint only answers when
	// at least one application is configured.
	a.api.SSO = sso.NewVerifier()
	a.api.SetBasePath(a.router.BasePath())
	a.api.SetFrontendSource(a.source)
	a.api.SetStaleFrontendVersion(a.staleFrontend)
	// The event log is optional: a container that cannot write a file still
	// serves requests, and stderr remains available.
	if logCfg := cfg.Logging; logCfg.Enabled {
		eventLog, err := logger.New(logger.Config{
			File:    logCfg.File,
			Level:   logCfg.Level,
			MaxSize: logCfg.MaxSize,
		})
		if err != nil {
			log.Printf("warning: event logging disabled: %v", err)
		} else {
			a.log = eventLog
			a.api.Log = eventLog
			a.logLevel.Store(logCfg.Level)
			// Name the destination as the operator configured it; "-" means
			// standard output, so say so rather than leaving a bare dash in
			// the startup message.
			destination := logCfg.File
			if destination == logger.Stdout {
				destination = "stdout"
			}
			log.Printf("event log: %s (level %s)", destination, logCfg.Level)
		}
	}

	a.api.SetRoot(root, root.Description())
	if err := a.api.ReloadShareManager(); err != nil {
		return err
	}

	// Remove chunk staging left over from interrupted uploads, then keep
	// sweeping: a server that runs for weeks would otherwise never clean.
	a.api.StartUploadCleanup(a.ctx)
	return nil
}

// routes registers HTTP routes.
func (a *App) routes() {
	// HTML entrypoint.
	a.router.Get("/", func(w http.ResponseWriter, r *http.Request, p router.Params) {
		a.serveIndex(w, r)
	})
	// A share landing page is a public URL; the token is the authorisation.
	// It serves the same interface, which recognises the path and shows only
	// the share view.
	a.router.Get("/s/{token}", a.serveShareIndex)

	a.registerFunctionRoutes(a.router)

	// The log level is applied per request so an administrator can switch to
	// debug (or quieten a noisy log) from the Settings tab without a restart.
	a.router.Use(func(next router.Handler) router.Handler {
		return func(w http.ResponseWriter, r *http.Request, p router.Params) {
			if a.log != nil {
				if want := a.config.Get().Logging.Level; a.logLevel.Load() != want {
					a.log.SetLevel(want)
					a.logLevel.Store(want)
				}
			}
			next(w, r, p)
		}
	})
}

// serveIndex writes the embedded index.html.
func (a *App) serveIndex(w http.ResponseWriter, r *http.Request) {
	a.writeIndex(w, r, "no-cache")
}

// serveShareIndex serves the interface for a share landing page.
//
// The URL carries the token, so the page is never stored and must not leak
// that URL to another origin through the Referer header when the recipient
// follows a link from it. Search engines are told not to index it.
func (a *App) serveShareIndex(w http.ResponseWriter, r *http.Request, _ router.Params) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	a.writeIndex(w, r, "no-store")
}

// writeIndex writes index.html with the configured cache policy.
func (a *App) writeIndex(w http.ResponseWriter, r *http.Request, cacheControl string) {
	data, err := fs.ReadFile(a.frontend, "index.html")
	if err != nil {
		http.Error(w, http.StatusText(http.StatusNotFound), http.StatusNotFound)
		return
	}
	// The mount prefix is substituted once per page load; the browser then
	// resolves every relative URL against it. "apiBase" is also handed to the
	// script as a data attribute so the API client never has to guess.
	base := a.router.BasePath()
	page := strings.ReplaceAll(string(data), "{{BASE_PATH}}", base)
	page = strings.ReplaceAll(page, "{{API_BASE}}", a.apiBase())
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", cacheControl)
	if w.Header().Get("Content-Security-Policy") == "" {
		w.Header().Set("Content-Security-Policy", contentSecurityPolicy(page, a.config.Get().Security.FrameAncestors))
	}
	w.Write([]byte(page))
}

// newCSRF builds the signed double-submit protector, scoped to the mount point
// and keyed by the session key.
func newCSRF(secure bool, basePath string, key []byte) *security.CSRF {
	c := security.NewCSRFWithKey(secure, key)
	c.Path = basePath
	return c
}

// apiBase returns the prefix the API lives under, without a trailing slash.
func (a *App) apiBase() string { return a.router.BasePath() }

// ServeHTTP implements http.Handler. Requests for embedded assets are served
// directly; everything else goes through the router.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// The IP allow and deny lists and the response headers belong to the whole
	// application, not to the router: assets are served before the router runs,
	// so a blocked address must be refused and every response must carry the
	// headers here as well.
	// Apply response headers before the IP filter so a blocked response still
	// carries the security headers (nosniff, frame policy, and so on).
	for name, value := range a.responseHeaders() {
		if value != "" {
			w.Header().Set(name, value)
		}
	}
	if !a.api.IPFilter.Allow(r) {
		// A share URL contains a working credential, so the path must not be
		// copied into the log even when the request is refused. Both the
		// landing/download path and the public metadata endpoint carry the
		// token in the path.
		loggedPath := r.URL.Path
		base := a.router.BasePath()
		for _, prefix := range []string{"/s/", "/api/share/"} {
			if strings.HasPrefix(loggedPath, base+prefix) {
				loggedPath = base + prefix + "[redacted]"
				break
			}
		}
		fields := logger.RequestFields(r)
		fields["path"] = loggedPath
		a.api.Log.Warn(logger.EventIPBlocked, "blocked by the IP allow/deny lists", fields)
		http.Error(w, http.StatusText(http.StatusForbidden), http.StatusForbidden)
		return
	}
	a.serveHTTP(w, r)
}

// responseHeaders merges the built-in response headers with the configured
// overrides. X-Frame-Options cannot express more than one allowed origin, so
// its default follows frame_ancestors: SAMEORIGIN for 'self', DENY for 'none',
// and omitted when other origins may frame the application (the CSP
// frame-ancestors directive enforces the list). An explicit X-Frame-Options in
// security.headers always wins.
func (a *App) responseHeaders() map[string]string {
	cfg := a.config.Get()
	headers := security.MergeHeaders(security.DefaultHeaders(), cfg.Security.Headers)
	if hasHeader(cfg.Security.Headers, "X-Frame-Options") {
		return headers
	}
	switch strings.TrimSpace(cfg.Security.FrameAncestors) {
	case security.DefaultFrameAncestors:
		// SAMEORIGIN is already the default.
	case "'none'":
		headers["X-Frame-Options"] = "DENY"
	default:
		delete(headers, "X-Frame-Options")
	}
	return headers
}

func hasHeader(headers map[string]string, name string) bool {
	for key := range headers {
		if strings.EqualFold(key, name) {
			return true
		}
	}
	return false
}

// serveHTTP dispatches a request after the application-wide filters and
// headers have been applied.
func (a *App) serveHTTP(w http.ResponseWriter, r *http.Request) {
	original := r
	// Assets are served before the router runs, so the mount prefix has to be
	// stripped here too: the router does it for API routes only.
	if base := a.router.BasePath(); base != "" {
		rest, ok := strings.CutPrefix(r.URL.Path, base)
		if !ok || (rest != "" && !strings.HasPrefix(rest, "/")) {
			http.NotFound(w, r)
			return
		}
		r2 := r.Clone(r.Context())
		r2.URL.Path = rest
		if r2.URL.Path == "" {
			r2.URL.Path = "/"
		}
		r = r2
	}

	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		if name := assetPath(r.URL.Path); name != "" {
			if a.static.exists(name) {
				a.static.serve(w, r, name)
				return
			}
			// A missing asset must not fall through to the router: browsers
			// then report a confusing "disallowed MIME type" error for the
			// text/plain 404 body instead of a plain 404. Answer directly with
			// the expected content type so the real problem (a missing file or
			// a broken import) is obvious.
			//
			// The body is fixed: echoing the requested name would make this an
			// HTML or SVG document written by the requester, and the asset
			// branch runs before the router and its CSRF-protected API.
			w.Header().Set("Content-Type", contentTypeForAsset(name))
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.WriteHeader(http.StatusNotFound)
			if r.Method != http.MethodHead {
				w.Write([]byte("404 asset not found"))
			}
			return
		}
	}
	// The router strips the prefix itself, so give it the original request.
	a.router.ServeHTTP(w, original)
}

// contentTypeForAsset returns the content type implied by an asset name.
func contentTypeForAsset(name string) string {
	switch path.Ext(name) {
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".html":
		return "text/html; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	}
	return "text/plain; charset=utf-8"
}

// Close stops background work and releases resources.
func (a *App) Close() error {
	a.cancel()
	return a.log.Close()
}

// ListenAndServe starts the HTTP server on addr, or on the descriptors
// inherited through systemd socket activation when they are present. An
// address beginning with "unix:" listens on a Unix domain socket; anything
// else is a TCP address.
func (a *App) ListenAndServe(addr string) error {
	ln, unixPath, systemd, err := openListener(addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	if systemd {
		log.Printf("listening on systemd socket %s%s", ln.Addr(), a.router.BasePath())
	} else if unixPath != "" {
		log.Printf("listening on unix:%s%s", unixPath, a.router.BasePath())
	} else {
		log.Printf("listening on http://%s%s/", addr, a.router.BasePath())
	}
	// Bound the header read and idle keep-alive time so a Slowloris client
	// cannot hold connections open indefinitely. ReadTimeout and WriteTimeout
	// stay zero because uploads and downloads may legitimately be large.
	srv := &http.Server{
		Handler:           a,
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	return srv.Serve(ln)
}

// openListener chooses the systemd inherited socket when present, otherwise
// opens the listener described by addr.
func openListener(addr string) (ln net.Listener, unixPath string, systemd bool, err error) {
	if ln, active, err := systemdListener(); active || err != nil {
		return ln, "", active, err
	}
	ln, unixPath, err = listen(addr)
	if err != nil {
		return nil, "", false, err
	}
	return ln, unixPath, false, nil
}

// listen opens the configured HTTP listener. A unix:/path address returns the
// socket path in the second result; TCP returns "".
func listen(addr string) (net.Listener, string, error) {
	if strings.HasPrefix(addr, "unix:") {
		socketPath := strings.TrimPrefix(addr, "unix:")
		if socketPath == "" {
			return nil, "", errors.New("unix socket path is required after unix:")
		}
		ln, err := listenUnix(socketPath)
		if err != nil {
			return nil, "", err
		}
		return ln, socketPath, nil
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, "", err
	}
	return ln, "", nil
}

// listenUnix prepares a Unix domain socket path. A stale socket left by a
// crashed process is removed; a regular file or a live socket is refused so a
// typo cannot delete unrelated data or steal another server's socket.
func listenUnix(socketPath string) (net.Listener, error) {
	info, err := os.Lstat(socketPath)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSocket == 0 {
			return nil, fmt.Errorf("unix socket path %s exists and is not a socket", socketPath)
		}
		conn, dialErr := net.DialTimeout("unix", socketPath, time.Second)
		if dialErr == nil {
			conn.Close()
			return nil, fmt.Errorf("unix socket %s is already in use", socketPath)
		}
		if !errors.Is(dialErr, syscall.ECONNREFUSED) && !errors.Is(dialErr, os.ErrNotExist) {
			return nil, fmt.Errorf("unix socket %s is not usable: %w", socketPath, dialErr)
		}
		if err := os.Remove(socketPath); err != nil {
			return nil, fmt.Errorf("remove stale unix socket %s: %w", socketPath, err)
		}
	case !errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("stat unix socket %s: %w", socketPath, err)
	}

	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return nil, fmt.Errorf("listen on unix:%s: %w", socketPath, err)
	}
	// The proxy usually runs as another user in the same group; the directory
	// controls who can reach the socket at all.
	if err := os.Chmod(socketPath, 0o660); err != nil {
		ln.Close()
		return nil, fmt.Errorf("set unix socket mode on %s: %w", socketPath, err)
	}
	return ln, nil
}

// assetPath converts a URL path into a relative asset name. It returns "" for
// paths that do not look like embedded files (e.g. "/" or "/api/ping").
func assetPath(urlPath string) string {
	for _, prefix := range []string{"/css/", "/js/", "/img/"} {
		if rest, ok := strings.CutPrefix(urlPath, prefix); ok {
			return prefix[1:] + rest
		}
	}
	return ""
}

// staticServer serves a subtree of an fs.FS.
type staticServer struct {
	root fs.FS
}

func newStaticServer(root fs.FS) *staticServer {
	return &staticServer{root: root}
}

func (s *staticServer) exists(name string) bool {
	_, err := fs.Stat(s.root, name)
	return err == nil
}

func (s *staticServer) serve(w http.ResponseWriter, r *http.Request, name string) {
	http.ServeFileFS(w, r, s.root, name)
}
