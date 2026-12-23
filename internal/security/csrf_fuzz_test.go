package security

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func FuzzCSRFValid(f *testing.F) {
	c := NewCSRF(false)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	valid, _, err := c.Token(r)
	if err != nil {
		f.Fatal(err)
	}
	f.Add(valid, valid)
	f.Add("", "")
	f.Add(valid, "")
	f.Add("", valid)
	f.Add(valid, valid+"x")
	f.Add("a;b", "a;b")
	f.Add("a=b", "a=b")

	f.Fuzz(func(t *testing.T, cookieValue, headerValue string) {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		r.Header.Add("Cookie", c.CookieName+"="+cookieValue)
		if headerValue != "" {
			r.Header.Set(c.Header, headerValue)
		}
		if err := c.Valid(r); err != nil {
			return
		}
		// A request can only validate when a parsed cookie matches the header.
		// Whether the value is signed is enforced by the CSRF implementation;
		// this invariant also holds for the pre-signing double-submit format.
		cookie, err := r.Cookie(c.CookieName)
		if err != nil {
			t.Fatalf("Valid accepted a request without a parseable cookie: %v", err)
		}
		if cookie.Value == "" || cookie.Value != headerValue {
			t.Fatalf("Valid accepted cookie %q and header %q", cookie.Value, headerValue)
		}
	})
}
