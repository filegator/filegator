package security

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNewTokenIsRandom(t *testing.T) {
	a, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewToken()
	if err != nil {
		t.Fatal(err)
	}
	if a == b {
		t.Fatal("tokens repeat")
	}
	if len(a) < 40 {
		t.Errorf("token too short: %d chars", len(a))
	}
}

func TestTokenIssuesWhenMissing(t *testing.T) {
	c := NewCSRF(false)
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	token, fresh, err := c.Token(r)
	if err != nil {
		t.Fatal(err)
	}
	if !fresh || token == "" {
		t.Fatalf("token = %q fresh = %v", token, fresh)
	}
}

func TestTokenReusesAValidCookieForTheSameSession(t *testing.T) {
	c := NewCSRF(false)

	// An arbitrary/unsigned value (for example a fixated cookie) is replaced.
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(&http.Cookie{Name: c.CookieName, Value: "existing"})
	token, fresh, err := c.Token(r)
	if err != nil {
		t.Fatal(err)
	}
	if !fresh || token == "existing" {
		t.Fatalf("unsigned existing token was reused: token = %q fresh = %v", token, fresh)
	}

	// A signed token bound to the request's session is reused.
	const session = "session-value"
	signed, err := c.IssueForSession(session)
	if err != nil {
		t.Fatal(err)
	}
	r = httptest.NewRequest(http.MethodGet, "/", nil)
	r.AddCookie(&http.Cookie{Name: CookieName, Value: session})
	r.AddCookie(&http.Cookie{Name: c.CookieName, Value: signed})
	token, fresh, err = c.Token(r)
	if err != nil {
		t.Fatal(err)
	}
	if fresh || token != signed {
		t.Errorf("valid token was not reused: token = %q fresh = %v", token, fresh)
	}
}

func TestCookieIsReadableByJS(t *testing.T) {
	c := NewCSRF(false)
	cookie := c.Cookie("abc")
	if cookie.HttpOnly {
		t.Error("csrf cookie must not be HttpOnly")
	}
	if cookie.Path != "/" {
		t.Errorf("Path = %q", cookie.Path)
	}
	if cookie.Secure {
		t.Error("Secure should follow configuration")
	}
	if !NewCSRF(true).Cookie("x").Secure {
		t.Error("Secure flag not applied")
	}
}

func TestValidRequiresBothAndCorrectSession(t *testing.T) {
	c := NewCSRF(false)
	const session = "session-1"
	token, err := c.IssueForSession(session)
	if err != nil {
		t.Fatal(err)
	}

	newReq := func(cookie, header, sessionCookie string) *http.Request {
		r := httptest.NewRequest(http.MethodPost, "/", nil)
		if sessionCookie != "" {
			r.AddCookie(&http.Cookie{Name: CookieName, Value: sessionCookie})
		}
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: c.CookieName, Value: cookie})
		}
		if header != "" {
			r.Header.Set(c.Header, header)
		}
		return r
	}

	cases := []struct {
		name          string
		cookie, hdr   string
		sessionCookie string
		wantErr       bool
	}{
		{"match", token, token, session, false},
		{"different session", token, token, "session-2", true},
		{"no session", token, token, "", true},
		{"no cookie", "", token, session, true},
		{"no header", token, "", session, true},
		{"mismatch", token, token + "x", session, true},
		{"unsigned token", "token123", "token123", session, true},
		{"empty both", "", "", session, true},
	}
	for _, tc := range cases {
		err := c.Valid(newReq(tc.cookie, tc.hdr, tc.sessionCookie))
		if tc.wantErr && !errors.Is(err, ErrCSRF) {
			t.Errorf("%s: got %v, want ErrCSRF", tc.name, err)
		}
		if !tc.wantErr && err != nil {
			t.Errorf("%s: unexpected error %v", tc.name, err)
		}
	}
}

func TestClearExpiresTheCookie(t *testing.T) {
	c := NewCSRF(false)
	c.Path = "/browser"
	cookie := c.Clear()
	if cookie.Name != CSRFCookieName || cookie.Value != "" || cookie.MaxAge >= 0 {
		t.Errorf("Clear cookie = %+v", cookie)
	}
	if cookie.Path != "/browser" || cookie.HttpOnly {
		t.Errorf("Clear cookie path/flags = %+v", cookie)
	}
}

func TestCSRFHeaderName(t *testing.T) {
	if NewCSRF(false).Header != "X-CSRF-Token" {
		t.Errorf("Header = %q", NewCSRF(false).Header)
	}
}
