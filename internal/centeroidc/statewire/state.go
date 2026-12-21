// Package statewire exposes short-lived OIDC state only on the private local
// Store listener. Never mount it on the network dispatch handler.
package statewire

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/centeroidc"
)

const Prefix = "/v1/auth/"

type flowRequest struct {
	State   string
	Flow    centeroidc.Flow
	Browser [32]byte
}

type sessionRequest struct {
	Old, New [32]byte
	Session  centeroidc.Session
}

type empty struct{}

// Routes share bounded ephemeral state across clients of one private backend.
// Neither transient PKCE verifiers nor session records enter JSON snapshots.
func Routes(flows centeroidc.FlowStore, sessions centeroidc.Sessions) http.Handler {
	m := http.NewServeMux()
	bind(m, "flow-save", func(ctx context.Context, q flowRequest) (empty, error) {
		now := time.Now()
		if len(q.State) != 43 || len(q.Flow.Nonce) != 43 || len(q.Flow.Verifier) < 43 || len(q.Flow.Verifier) > 128 || q.Flow.BrowserHash == ([32]byte{}) ||
			!now.Before(q.Flow.ExpiresAt) || q.Flow.ExpiresAt.After(now.Add(5*time.Minute)) {
			return empty{}, centeroidc.ErrDenied
		}
		return empty{}, flows.Save(ctx, q.State, q.Flow)
	})
	bind(m, "flow-consume", func(ctx context.Context, q flowRequest) (centeroidc.Flow, error) {
		if len(q.State) != 43 || q.Browser == ([32]byte{}) {
			return centeroidc.Flow{}, centeroidc.ErrDenied
		}
		return flows.Consume(ctx, q.State, q.Browser, time.Now())
	})
	bind(m, "session-replace", func(ctx context.Context, q sessionRequest) (empty, error) {
		now := time.Now()
		if !now.Before(q.Session.ExpiresAt) || q.Session.ExpiresAt.After(now.Add(8*time.Hour)) || len(q.Session.Subject.Issuer) > 2048 || len(q.Session.Subject.ID) > 255 {
			return empty{}, centeroidc.ErrDenied
		}
		return empty{}, sessions.Replace(ctx, q.Old, q.New, q.Session)
	})
	bind(m, "session-current", sessions.Current)
	bind(m, "session-revoke", func(ctx context.Context, key [32]byte) (empty, error) { return empty{}, sessions.Revoke(ctx, key) })
	return m
}

func bind[Q, R any](m *http.ServeMux, op string, f func(context.Context, Q) (R, error)) {
	m.HandleFunc("POST "+Prefix+op, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		var q *Q
		d := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
		d.DisallowUnknownFields()
		if d.Decode(&q) != nil || q == nil || d.Decode(new(any)) != io.EOF {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		out, err := f(r.Context(), *q)
		if errors.Is(err, centeroidc.ErrDenied) {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(out)
	})
}

type Client struct {
	http *http.Client
	base string
}

var _ centeroidc.FlowStore = (*Client)(nil)
var _ centeroidc.Sessions = (*Client)(nil)

func NewClient(socket string) *Client {
	return &Client{base: "http://store", http: &http.Client{Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}}
}

// NetworkClient shares ephemeral auth state over a dedicated session mTLS
// origin. Never point this at the Store dispatch listener.
func NetworkClient(base string, h *http.Client) (*Client, error) {
	if base == "" || h == nil {
		return nil, centeroidc.ErrDenied
	}
	u, err := url.Parse(base)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return nil, centeroidc.ErrDenied
	}
	return &Client{http: h, base: strings.TrimRight(base, "/")}, nil
}

func (c *Client) CloseIdleConnections() { c.http.CloseIdleConnections() }

func call[R, Q any](ctx context.Context, c *Client, op string, q Q) (R, error) {
	var out R
	body, err := json.Marshal(q)
	if err != nil {
		return out, centeroidc.ErrDenied
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+Prefix+op, bytes.NewReader(body))
	if err != nil {
		return out, centeroidc.ErrDenied
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return out, centeroidc.ErrUnavailable
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusForbidden {
		return out, centeroidc.ErrDenied
	}
	if res.StatusCode != http.StatusOK {
		return out, centeroidc.ErrUnavailable
	}
	d := json.NewDecoder(io.LimitReader(res.Body, 8193))
	d.DisallowUnknownFields()
	var ptr *R
	if d.Decode(&ptr) != nil || ptr == nil || d.Decode(new(any)) != io.EOF {
		return out, centeroidc.ErrUnavailable
	}
	return *ptr, nil
}

func (c *Client) Save(ctx context.Context, state string, f centeroidc.Flow) error {
	_, err := call[empty](ctx, c, "flow-save", flowRequest{State: state, Flow: f})
	return err
}
func (c *Client) Consume(ctx context.Context, state string, browser [32]byte, _ time.Time) (centeroidc.Flow, error) {
	return call[centeroidc.Flow](ctx, c, "flow-consume", flowRequest{State: state, Browser: browser})
}
func (c *Client) Replace(ctx context.Context, old, new [32]byte, s centeroidc.Session) error {
	_, err := call[empty](ctx, c, "session-replace", sessionRequest{Old: old, New: new, Session: s})
	return err
}
func (c *Client) Current(ctx context.Context, key [32]byte) (centeroidc.Session, error) {
	return call[centeroidc.Session](ctx, c, "session-current", key)
}
func (c *Client) Revoke(ctx context.Context, key [32]byte) error {
	_, err := call[empty](ctx, c, "session-revoke", key)
	return err
}
