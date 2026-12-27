package centeroidc

import (
	"context"
	"crypto/sha256"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
)

const (
	bindingCookie   = "__Host-zl-login"
	sessionCookie   = "__Host-zl-session"
	sessionLifetime = 8 * time.Hour
)

type LoginFlow interface {
	Begin(ctx context.Context, browser string) (string, error)
	Finish(ctx context.Context, browser, state, code string) (Identity, error)
}

type Session struct {
	Subject       centerpolicy.Subject
	Email         string `json:"Email,omitempty"`
	EmailVerified bool   `json:"EmailVerified,omitempty"`
	ExpiresAt     time.Time
}

// Sessions is independent of the IdP's access token. Replace must atomically
// retire any old browser session and create a new one, including across replicas.
type Sessions interface {
	Replace(ctx context.Context, oldHash, newHash [32]byte, s Session) error
	Current(ctx context.Context, hash [32]byte) (Session, error)
	Revoke(ctx context.Context, hash [32]byte) error
}

type Web struct {
	flow            LoginFlow
	sessions        Sessions
	origin, host    string
	sessionSameSite http.SameSite
	silentOrigins   []string
}

func NewWeb(flow LoginFlow, sessions Sessions, origin string, sessionSameSite http.SameSite) (*Web, error) {
	u, err := url.Parse(origin)
	if err != nil || !httpsURL(origin) || u.Path != "" || u.RawQuery != "" || u.ForceQuery || flow == nil || sessions == nil {
		return nil, ErrDenied
	}
	return &Web{flow: flow, sessions: sessions, origin: origin, host: u.Host, sessionSameSite: sessionSameSite}, nil
}

// RoutesWithSilentLogin enables top-level OIDC SSO for explicitly trusted UI origins.
func (w Web) RoutesWithSilentLogin(origins []string) http.Handler {
	w.silentOrigins = slices.Clone(origins)
	return w.Routes()
}

func (w *Web) Routes() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /auth/login", func(out http.ResponseWriter, r *http.Request) { w.begin(out, r, "") })
	if len(w.silentOrigins) > 0 {
		m.HandleFunc("GET /auth/silent", func(out http.ResponseWriter, r *http.Request) {
			origin := r.URL.Query().Get("origin")
			if origin == "" || !slices.Contains(w.silentOrigins, origin) {
				http.Error(out, "origin rejected", http.StatusForbidden)
				return
			}
			w.begin(out, r, origin)
		})
	}
	m.HandleFunc("GET /auth/callback", w.finish)
	m.HandleFunc("POST /auth/logout", w.logout)
	return http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Cache-Control", "no-store")
		out.Header().Set("Referrer-Policy", "no-referrer")
		if !w.secure(r) {
			http.Error(out, "secure origin required", http.StatusForbidden)
			return
		}
		m.ServeHTTP(out, r)
	})
}

func (w *Web) secure(r *http.Request) bool { return r.TLS != nil && r.Host == w.host }

func (w *Web) begin(out http.ResponseWriter, r *http.Request, origin string) {
	secret, err := randomSecret()
	if err != nil {
		http.Error(out, "login unavailable", http.StatusServiceUnavailable)
		return
	}
	dest, err := w.flow.Begin(r.Context(), secret)
	if err != nil {
		http.Error(out, "login unavailable", http.StatusServiceUnavailable)
		return
	}
	if origin != "" {
		u, err := url.Parse(dest)
		if err != nil || u.Query().Get("state") == "" {
			http.Error(out, "login unavailable", http.StatusServiceUnavailable)
			return
		}
		q := u.Query()
		q.Set("prompt", "none")
		u.RawQuery = q.Encode()
		dest = u.String()
		// Keep routing metadata in the same short-lived HttpOnly cookie as the
		// browser binding so a subsequent interactive login supersedes both.
		secret += "|" + q.Get("state") + "|" + origin
	}
	cookie(out, bindingCookie, secret, int(flowLifetime/time.Second), http.SameSiteLaxMode)
	http.Redirect(out, r, dest, http.StatusSeeOther)
}

func (w *Web) finish(out http.ResponseWriter, r *http.Request) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	b, cookieErr := r.Cookie(bindingCookie)
	if err != nil || cookieErr != nil || len(q["state"]) != 1 {
		http.Error(out, "login denied", http.StatusUnauthorized)
		return
	}
	dest := "/"
	browser, meta, silent := strings.Cut(b.Value, "|")
	if silent {
		state, origin, ok := strings.Cut(meta, "|")
		if !ok || state == "" || state != q.Get("state") || !slices.Contains(w.silentOrigins, origin) {
			http.Error(out, "login denied", http.StatusUnauthorized)
			return
		}
		dest = origin + "/app#viewer-login"
		if q.Has("error") && !q.Has("code") {
			cookie(out, bindingCookie, "", -1, http.SameSiteLaxMode)
			http.Redirect(out, r, dest, http.StatusSeeOther)
			return
		}
	}
	if len(q["code"]) != 1 || q.Has("error") {
		http.Error(out, "login denied", http.StatusUnauthorized)
		return
	}
	user, err := w.flow.Finish(r.Context(), browser, q.Get("state"), q.Get("code"))
	if err != nil {
		http.Error(out, "login denied", http.StatusUnauthorized)
		return
	}
	secret, err := randomSecret()
	if err != nil {
		http.Error(out, "login unavailable", http.StatusServiceUnavailable)
		return
	}
	if err := w.sessions.Replace(r.Context(), sessionHash(r), sha256.Sum256([]byte(secret)), Session{Subject: user.Subject, Email: user.Email, EmailVerified: user.EmailVerified, ExpiresAt: time.Now().Add(sessionLifetime)}); err != nil {
		http.Error(out, "login unavailable", http.StatusServiceUnavailable)
		return
	}
	cookie(out, bindingCookie, "", -1, http.SameSiteLaxMode)
	cookie(out, sessionCookie, secret, int(sessionLifetime/time.Second), w.sessionSameSite)
	http.Redirect(out, r, dest, http.StatusSeeOther)
}

func (w *Web) logout(out http.ResponseWriter, r *http.Request) {
	// Do not accept a cross-origin or origin-less browser logout.
	if r.Header.Get("Origin") != w.origin {
		http.Error(out, "origin rejected", http.StatusForbidden)
		return
	}
	if err := w.sessions.Revoke(r.Context(), sessionHash(r)); err != nil {
		http.Error(out, "logout unavailable", http.StatusServiceUnavailable)
		return
	}
	cookie(out, sessionCookie, "", -1, w.sessionSameSite)
	out.WriteHeader(http.StatusNoContent)
}

// User verifies browser session identity only. App mutations still need their
// own origin check and Workspace authorization, using the returned subject.
func (w *Web) User(r *http.Request) (centerpolicy.Subject, error) {
	identity, err := w.Identity(r)
	return identity.Subject, err
}

func (w *Web) Identity(r *http.Request) (Identity, error) {
	if !w.secure(r) {
		return Identity{}, ErrDenied
	}
	s, err := w.sessions.Current(r.Context(), sessionHash(r))
	if err != nil {
		return Identity{}, err
	}
	if s.Subject.Issuer == "" || s.Subject.ID == "" || !time.Now().Before(s.ExpiresAt) {
		return Identity{}, ErrDenied
	}
	return Identity{Subject: s.Subject, Email: s.Email, EmailVerified: s.EmailVerified}, nil
}

func sessionHash(r *http.Request) [32]byte {
	c, err := r.Cookie(sessionCookie)
	if err != nil || len(c.Value) != 43 {
		return [32]byte{}
	}
	return sha256.Sum256([]byte(c.Value))
}

func cookie(w http.ResponseWriter, name, value string, max int, sameSite http.SameSite) {
	http.SetCookie(w, &http.Cookie{Name: name, Value: value, MaxAge: max, Path: "/", Secure: true, HttpOnly: true, SameSite: sameSite})
}

// MemorySessions is development-only. It never stores the bearer cookie.
type MemorySessions struct {
	// RecordEmail stores only verified directory labels. An empty email clears a stale label.
	RecordEmail func(context.Context, centerpolicy.Subject, string) error
	mu          sync.Mutex
	records     map[[32]byte]Session
}

func (m *MemorySessions) Replace(ctx context.Context, oldHash, newHash [32]byte, s Session) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if newHash == ([32]byte{}) || oldHash == newHash || s.Subject.Issuer == "" || s.Subject.ID == "" {
		return ErrDenied
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.records == nil {
		m.records = make(map[[32]byte]Session)
	}
	now := time.Now()
	for k, row := range m.records {
		if !now.Before(row.ExpiresAt) {
			delete(m.records, k)
		}
	}
	if _, exists := m.records[newHash]; exists {
		return ErrUnavailable
	}
	if _, exists := m.records[oldHash]; !exists && len(m.records) >= 4096 {
		return ErrUnavailable
	}
	if m.RecordEmail != nil {
		email := ""
		if s.EmailVerified {
			email = s.Email
		}
		if err := m.RecordEmail(ctx, s.Subject, email); err != nil {
			return ErrUnavailable
		}
	}
	delete(m.records, oldHash)
	m.records[newHash] = s
	return nil
}

func (m *MemorySessions) Current(ctx context.Context, hash [32]byte) (Session, error) {
	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.records[hash]
	if !ok || !time.Now().Before(s.ExpiresAt) {
		return Session{}, ErrDenied
	}
	return s, nil
}

func (m *MemorySessions) Revoke(ctx context.Context, hash [32]byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.records, hash)
	return nil
}
