package security

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
)

// DefaultFrameAncestors is the CSP frame-ancestors value used until an
// administrator allows another origin to embed the interface.
const DefaultFrameAncestors = "'self'"

// ValidateFrameAncestors checks a CSP frame-ancestors source list. The value is
// written into a response header, so it must not contain a directive
// separator, control characters or anything a browser would not accept as a
// source expression.
func ValidateFrameAncestors(value string) error {
	for _, r := range value {
		if r < 0x20 || r == 0x7f {
			return errors.New("contains control characters")
		}
	}
	tokens := strings.Fields(value)
	if len(tokens) == 0 {
		return errors.New("must not be empty")
	}
	hasNone := false
	for _, token := range tokens {
		if strings.ContainsAny(token, ";,\"\\") || strings.ContainsAny(token, "\r\n\x00") {
			return fmt.Errorf("invalid source %q", token)
		}
		switch token {
		case "'self'":
			continue
		case "'none'":
			hasNone = true
			continue
		case "*":
			continue
		}
		if strings.Contains(token, "'") {
			return fmt.Errorf("invalid source %q", token)
		}
		// Scheme-only source, e.g. "https:".
		if strings.HasSuffix(token, ":") && !strings.Contains(token, "://") {
			scheme := strings.ToLower(strings.TrimSuffix(token, ":"))
			if scheme != "http" && scheme != "https" {
				return fmt.Errorf("unsupported scheme %q", token)
			}
			continue
		}
		raw := token
		if strings.HasPrefix(raw, "//") {
			raw = "https:" + raw
		} else if !strings.Contains(raw, "://") {
			raw = "https://" + raw
		}
		u, err := url.Parse(raw)
		if err != nil {
			return fmt.Errorf("invalid source %q", token)
		}
		scheme := strings.ToLower(u.Scheme)
		if scheme != "http" && scheme != "https" {
			return fmt.Errorf("unsupported scheme %q", token)
		}
		if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return fmt.Errorf("invalid source %q", token)
		}
		host := u.Hostname()
		if host == "" {
			return fmt.Errorf("invalid source %q", token)
		}
		if strings.Contains(host, "*") {
			if !strings.HasPrefix(host, "*.") || host == "*." || strings.Contains(host[2:], "*") {
				return fmt.Errorf("invalid wildcard host in %q", token)
			}
		}
	}
	if hasNone && len(tokens) > 1 {
		return errors.New("'none' cannot be combined with other sources")
	}
	return nil
}
