// Package centeroidc implements a transport-independent OIDC login flow. The
// HTTP adapter must provision a secure, HttpOnly, SameSite browser binding;
// this package does not issue a web session or grant Workspace permissions.
package centeroidc

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"
)

var (
	ErrDenied      = errors.New("oidc login denied")
	ErrUnavailable = errors.New("oidc login unavailable")
)

const flowLifetime = 5 * time.Minute

type Flow struct {
	Nonce, Verifier string
	BrowserHash     [32]byte
	ExpiresAt       time.Time
}

// FlowStore must make Consume atomic across Center replicas. A wrong browser
// binding cannot consume another browser's state. No API returns a consumed row.
type FlowStore interface {
	Save(ctx context.Context, state string, flow Flow) error
	Consume(ctx context.Context, state string, browser [32]byte, now time.Time) (Flow, error)
}

type Config struct{ Issuer, ClientID, ClientSecret, RedirectURL string }

type Login struct {
	issuer   string
	cfg      oauth2.Config
	verifier *oidc.IDTokenVerifier
	flows    FlowStore
	http     *http.Client
}

func New(ctx context.Context, c Config, flow FlowStore, h *http.Client) (*Login, error) {
	if c.ClientID == "" || !httpsURL(c.Issuer) || !httpsURL(c.RedirectURL) || flow == nil {
		return nil, ErrDenied
	}
	if h == nil {
		h = &http.Client{}
	}
	client := *h
	if client.Timeout <= 0 || client.Timeout > 15*time.Second {
		client.Timeout = 15 * time.Second
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	provider, err := oidc.NewProvider(oidc.ClientContext(ctx, &client), c.Issuer)
	if err != nil {
		return nil, ErrUnavailable
	}
	e := provider.Endpoint()
	if !httpsURL(e.AuthURL) || !httpsURL(e.TokenURL) {
		return nil, ErrDenied
	}
	var metadata struct {
		JWKS string `json:"jwks_uri"`
	}
	if err := provider.Claims(&metadata); err != nil || !httpsURL(metadata.JWKS) {
		return nil, ErrDenied
	}
	return &Login{issuer: c.Issuer, cfg: oauth2.Config{ClientID: c.ClientID, ClientSecret: c.ClientSecret, RedirectURL: c.RedirectURL, Endpoint: e, Scopes: []string{oidc.ScopeOpenID, "email"}}, verifier: provider.Verifier(&oidc.Config{ClientID: c.ClientID}), flows: flow, http: &client}, nil
}

func (l *Login) Begin(ctx context.Context, browser string) (string, error) {
	if len(browser) < 32 || len(browser) > 256 {
		return "", ErrDenied
	}
	state, err := randomSecret()
	if err != nil {
		return "", ErrUnavailable
	}
	nonce, err := randomSecret()
	if err != nil {
		return "", ErrUnavailable
	}
	f := Flow{Nonce: nonce, Verifier: oauth2.GenerateVerifier(), BrowserHash: sha256.Sum256([]byte(browser)), ExpiresAt: time.Now().Add(flowLifetime)}
	if err := l.flows.Save(ctx, state, f); err != nil {
		return "", ErrUnavailable
	}
	return l.cfg.AuthCodeURL(state, oidc.Nonce(nonce), oauth2.S256ChallengeOption(f.Verifier)), nil
}

// Identity includes display metadata. Only Subject identifies an account for authorization.
type Identity struct {
	centerpolicy.Subject
	Email         string `json:"Email,omitempty"`
	EmailVerified bool   `json:"EmailVerified,omitempty"`
}

func (l *Login) Finish(ctx context.Context, browser, state, code string) (Identity, error) {
	if len(browser) < 32 || len(browser) > 256 || len(state) != 43 || code == "" || len(code) > 4096 {
		return Identity{}, ErrDenied
	}
	f, err := l.flows.Consume(ctx, state, sha256.Sum256([]byte(browser)), time.Now())
	if err != nil {
		return Identity{}, err
	}
	ctx = oidc.ClientContext(ctx, l.http)
	tok, err := l.cfg.Exchange(ctx, code, oauth2.VerifierOption(f.Verifier))
	if err != nil {
		return Identity{}, ErrDenied
	}
	raw, ok := tok.Extra("id_token").(string)
	if !ok || len(raw) > 64<<10 {
		return Identity{}, ErrDenied
	}
	claims, err := l.verifier.Verify(ctx, raw)
	if err != nil || claims.Issuer != l.issuer || claims.Subject == "" || len(claims.Subject) > 255 || subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(f.Nonce)) != 1 {
		return Identity{}, ErrDenied
	}
	if len(claims.Audience) > 1 {
		var parties struct {
			AuthorizedParty string `json:"azp"`
		}
		if claims.Claims(&parties) != nil || parties.AuthorizedParty != l.cfg.ClientID {
			return Identity{}, ErrDenied
		}
	}
	identity := Identity{Subject: centerpolicy.Subject{Issuer: claims.Issuer, ID: claims.Subject}}
	var profile struct {
		Email    string `json:"email"`
		Verified bool   `json:"email_verified"`
	}
	if claims.Claims(&profile) == nil && len(profile.Email) <= 320 {
		identity.Email = strings.TrimSpace(profile.Email)
		identity.EmailVerified = profile.Verified && identity.Email != ""
	}
	return identity, nil
}

func httpsURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.User == nil && u.Fragment == "" && u.Opaque == ""
}

func randomSecret() (string, error) {
	var raw [32]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

// MemoryFlows is only for single-process development and tests. No session
// or login state can be recovered from this store after a restart.
type MemoryFlows struct {
	mu    sync.Mutex
	flows map[string]Flow
}

func (m *MemoryFlows) Save(ctx context.Context, state string, f Flow) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.flows == nil {
		m.flows = make(map[string]Flow)
	}
	now := time.Now()
	for state, f := range m.flows {
		if !now.Before(f.ExpiresAt) {
			delete(m.flows, state)
		}
	}
	if _, ok := m.flows[state]; ok || len(m.flows) >= 1024 {
		return ErrUnavailable
	}
	m.flows[state] = f
	return nil
}

func (m *MemoryFlows) Consume(ctx context.Context, state string, browser [32]byte, now time.Time) (Flow, error) {
	if err := ctx.Err(); err != nil {
		return Flow{}, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.flows[state]
	if !ok || !now.Before(f.ExpiresAt) || subtle.ConstantTimeCompare(f.BrowserHash[:], browser[:]) != 1 {
		return Flow{}, ErrDenied
	}
	delete(m.flows, state)
	return f, nil
}
