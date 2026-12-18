package security

import "testing"

func TestValidateFrameAncestors(t *testing.T) {
	valid := []string{
		"'self'",
		"'none'",
		"'self' https://wiki.example.com",
		"'self' http://localhost:3000 https://*.example.com",
		"https://example.com/archive",
		"example.com",
		"https:",
		"*",
	}
	for _, value := range valid {
		if err := ValidateFrameAncestors(value); err != nil {
			t.Errorf("%q rejected: %v", value, err)
		}
	}

	invalid := []string{
		"",
		"   ",
		"'self'; script-src 'unsafe-inline'",
		"'self' https://example.com\r\nX-Evil: 1",
		"'self'\nhttps://example.com",
		"'self', https://example.com",
		"'self' 'none'",
		"'unsafe-inline'",
		"javascript:alert(1)",
		"data:text/html,<script>",
		"https://example.com?x=1",
		"https://example.com#frag",
		"https://user:pass@example.com",
		"https://*.foo.*.example.com",
		"https://example.com\\evil",
	}
	for _, value := range invalid {
		if err := ValidateFrameAncestors(value); err == nil {
			t.Errorf("%q accepted", value)
		}
	}
}
