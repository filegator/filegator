package security

import (
	"net/http"
	"net/url"
	"strings"
)

// SameOrigin rejects browser requests that declare another origin. Modern
// browsers send Origin on state-changing requests, Sec-Fetch-Site on all
// requests, and Referer on navigations; any present header must point at this
// host. Requests carrying none of them (CLI and API clients) are allowed, and
// authenticated POST routes still require the CSRF token.
func SameOrigin(r *http.Request) bool {
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" {
		switch site {
		case "same-origin", "none":
		default:
			return false
		}
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
	} else if ref := r.Header.Get("Referer"); ref != "" {
		u, err := url.Parse(ref)
		if err != nil || u.Host == "" || !strings.EqualFold(u.Host, r.Host) {
			return false
		}
	}
	return true
}
