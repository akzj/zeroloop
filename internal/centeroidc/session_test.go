package centeroidc

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/akzj/zeroloop/internal/centerpolicy"
)

type testFlow struct{ browser string }

func (f *testFlow) Begin(_ context.Context, browser string) (string, error) {
	f.browser = browser
	return "https://idp.fixture/authorize?state=fixture-state", nil
}
func (f *testFlow) Finish(_ context.Context, browser, state, code string) (Identity, error) {
	if browser != f.browser || state != "fixture-state" || code != "fixture-code" {
		return Identity{}, ErrDenied
	}
	return Identity{Subject: centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-a"}, Email: "user@example.org"}, nil
}

func TestWebSessionRotationAndLogout(t *testing.T) {
	const origin = "https://center.fixture"
	web, err := NewWeb(new(testFlow), new(MemorySessions), origin, http.SameSiteLaxMode)
	if err != nil {
		t.Fatal(err)
	}
	request := func(method, path, source string, cookies ...*http.Cookie) *http.Request {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, nil)
		if source != "" {
			r.Header.Set("Origin", source)
		}
		for _, c := range cookies {
			if c != nil {
				r.AddCookie(c)
			}
		}
		return r
	}
	routes := web.Routes()
	run := func(r *http.Request, want int) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s = %d, want %d", r.Method, r.URL.Path, w.Code, want)
		}
		return w
	}
	find := func(w *httptest.ResponseRecorder, name string) *http.Cookie {
		t.Helper()
		for _, c := range w.Result().Cookies() {
			if c.Name == name {
				if !c.Secure || !c.HttpOnly || c.Path != "/" || c.Domain != "" || c.SameSite != http.SameSiteLaxMode {
					t.Fatalf("unsafe cookies: %+v", c)
				}
				return c
			}
		}
		t.Fatalf("cookie %s missing", name)
		return nil
	}
	login := func(old *http.Cookie) *http.Cookie {
		t.Helper()
		b := find(run(request(http.MethodGet, "/auth/login", ""), http.StatusSeeOther), bindingCookie)
		run(request(http.MethodGet, "/auth/callback?state=fixture-state&state=duplicate&code=fixture-code", "", b), http.StatusUnauthorized)
		w := run(request(http.MethodGet, "/auth/callback?state=fixture-state&code=fixture-code", "", b, old), http.StatusSeeOther)
		if w.Header().Get("Location") != "/" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("callback headers: %v", w.Header())
		}
		return find(w, sessionCookie)
	}
	old := login(nil)
	if who, err := web.Identity(request(http.MethodGet, "/", "", old)); err != nil || who.ID != "user-a" || who.Email != "user@example.org" {
		t.Fatalf("login %+v %v", who, err)
	}
	fresh := login(old)
	if old.Value == fresh.Value {
		t.Fatal("session not rotated")
	}
	if _, err := web.User(request(http.MethodGet, "/", "", old)); !errors.Is(err, ErrDenied) {
		t.Fatalf("old cookie after rotation: %v", err)
	}
	run(request(http.MethodPost, "/auth/logout", "https://elsewhere.fixture", fresh), http.StatusForbidden)
	if _, err := web.User(request(http.MethodGet, "/", "", fresh)); err != nil {
		t.Fatalf("cross-origin logout changed session: %v", err)
	}
	w := run(request(http.MethodPost, "/auth/logout", origin, fresh), http.StatusNoContent)
	if c := find(w, sessionCookie); c.MaxAge >= 0 {
		t.Fatalf("logout did not clear cookie: %+v", c)
	}
	if _, err := web.User(request(http.MethodGet, "/", "", fresh)); !errors.Is(err, ErrDenied) {
		t.Fatalf("session after logout: %v", err)
	}
	run(httptest.NewRequest(http.MethodGet, "http://center.fixture/auth/login", nil), http.StatusForbidden)
}

func TestSilentWebLogin(t *testing.T) {
	const viewer = "https://viewer.fixture"
	const ui = "https://ui.fixture"
	web, err := NewWeb(new(testFlow), new(MemorySessions), viewer, http.SameSiteNoneMode)
	if err != nil {
		t.Fatal(err)
	}
	routes := web.RoutesWithSilentLogin([]string{ui})
	get := func(path string, b *http.Cookie, want int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest("GET", viewer+path, nil)
		if b != nil {
			r.AddCookie(b)
		}
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s: got %d want %d", path, w.Code, want)
		}
		return w
	}
	get("/auth/silent?origin=https://other.fixture", nil, 403)
	for _, tc := range []struct {
		query   string
		code    int
		session bool
	}{
		{"state=fixture-state&code=fixture-code", 303, true},
		{"state=fixture-state&error=login_required", 303, false},
		{"state=wrong&error=login_required", 401, false},
		{"state=fixture-state&code=invalid", 401, false},
	} {
		start := get("/auth/silent?origin="+ui, nil, 303)
		if start.Header().Get("Location") != "https://idp.fixture/authorize?prompt=none&state=fixture-state" {
			t.Fatal("expected silent authorization")
		}
		end := get("/auth/callback?"+tc.query, start.Result().Cookies()[0], tc.code)
		if tc.code == 303 && end.Header().Get("Location") != ui+"/app#viewer-login" {
			t.Fatal("unexpected return destination")
		}
		issued := false
		for _, c := range end.Result().Cookies() {
			if c.Name == sessionCookie && c.Value != "" {
				issued = true
			}
		}
		if issued != tc.session {
			t.Errorf("session issued=%v for %s", issued, tc.query)
		}
	}
}
