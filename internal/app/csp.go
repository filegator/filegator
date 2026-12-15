package app

import (
	"crypto/sha256"
	"encoding/base64"
	"regexp"
	"strings"
)

var inlineScriptPattern = regexp.MustCompile(`(?is)<script\b([^>]*)>(.*?)</script>`)

// contentSecurityPolicy builds the CSP for index.html. The two boot scripts
// in <head> are inline, so their exact content is hashed at render time; the
// application modules and styles are same-origin files.
func contentSecurityPolicy(page string) string {
	var hashes []string
	seen := make(map[string]bool)
	for _, match := range inlineScriptPattern.FindAllStringSubmatch(page, -1) {
		if strings.Contains(strings.ToLower(match[1]), "src=") {
			continue
		}
		sum := sha256.Sum256([]byte(match[2]))
		hash := "'sha256-" + base64.StdEncoding.EncodeToString(sum[:]) + "'"
		if !seen[hash] {
			seen[hash] = true
			hashes = append(hashes, hash)
		}
	}
	scriptSrc := "'self'"
	if len(hashes) > 0 {
		scriptSrc += " " + strings.Join(hashes, " ")
	}
	return "default-src 'self'; " +
		"script-src " + scriptSrc + "; " +
		"style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data: http: https:; " +
		"font-src 'self'; " +
		"connect-src 'self'; " +
		"object-src 'none'; " +
		"base-uri 'self'; " +
		"form-action 'self'; " +
		"frame-ancestors 'self'"
}
