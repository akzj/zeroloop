// Package centernotifyunix is a private Unix socket adapter for lossy hints.
package centernotifyunix

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"regexp"
	"time"

	"github.com/akzj/zeroloop/internal/centerschedule"
	"github.com/akzj/zeroloop/internal/centerservicetls"
)

var executorID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_:.\-]{0,127}$`)

const (
	path       = "/v1/hints"
	pollWindow = 2 * time.Second
)

// Handler must run on a private serviceunix listener. Notify has no task,
// authorization, durable offsets or decryption APIs. A gap between polls can
// lose a hint by design, including the first hint after connection.
func Handler() http.Handler {
	bus := new(centerschedule.LocalNotify)
	m := http.NewServeMux()
	m.HandleFunc("POST "+path, func(w http.ResponseWriter, r *http.Request) {
		h, err := readHint(http.MaxBytesReader(w, r.Body, 512))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		bus.Hint(h)
		w.WriteHeader(http.StatusNoContent)
	})
	// Bound outstanding polls to keep dev resources predictable.
	pollSlots := make(chan struct{}, 128)
	m.HandleFunc("GET "+path, func(w http.ResponseWriter, r *http.Request) {
		select {
		case pollSlots <- struct{}{}:
			defer func() { <-pollSlots }()
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		ch, stop := bus.Subscribe()
		defer stop()
		timer := time.NewTimer(pollWindow)
		defer timer.Stop()
		select {
		case h := <-ch:
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(h)
		case <-r.Context().Done():
		case <-timer.C:
			w.WriteHeader(http.StatusNoContent)
		}
	})
	return m
}

func readHint(r io.Reader) (centerschedule.Hint, error) {
	var h centerschedule.Hint
	d := json.NewDecoder(r)
	d.DisallowUnknownFields()
	if err := d.Decode(&h); err != nil || !executorID.MatchString(h.ExecutorID) || d.Decode(new(any)) != io.EOF {
		return centerschedule.Hint{}, errors.New("invalid notification hint")
	}
	return h, nil
}

type Client struct {
	http *http.Client
	base string
}

var _ centerschedule.Notifier = (*Client)(nil)

func NewClient(socket string) *Client {
	return &Client{base: "http://notify", http: &http.Client{
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		}},
		Timeout:       pollWindow + time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

func (c *Client) CloseIdleConnections() { c.http.CloseIdleConnections() }

func (c *Client) Hint(h centerschedule.Hint) {
	// A slow or unavailable hint service cannot make a stored mutation fail.
	// Reconciliation is the recovery path, not retries of individual hints.
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	body, err := json.Marshal(h)
	if err != nil {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+path, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if resp, err := c.http.Do(req); err == nil {
		_ = resp.Body.Close()
	}
}

// Watch is best effort. It retries after unavailability without blocking the
// scheduler's independent polling loop. Cancel the context to release it.
func (c *Client) Watch(ctx context.Context) <-chan centerschedule.Hint {
	out := make(chan centerschedule.Hint, 1)
	go func() {
		defer close(out)
		for ctx.Err() == nil {
			h, ok, err := c.poll(ctx)
			if err != nil {
				t := time.NewTimer(250 * time.Millisecond)
				select {
				case <-t.C:
				case <-ctx.Done():
				}
				t.Stop()
			} else if ok {
				select {
				case out <- h:
				default:
				}
			}
		}
	}()
	return out
}

func (c *Client) poll(ctx context.Context) (centerschedule.Hint, bool, error) {
	var zero centerschedule.Hint
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+path, nil)
	if err != nil {
		return zero, false, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return zero, false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return zero, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		return zero, false, errors.New("notify unavailable")
	}
	h, err := readHint(io.LimitReader(resp.Body, 513))
	return h, err == nil, err
}

// Protect keeps the same lossy hint protocol, requiring a TLS-verified
// identity explicitly enrolled for this service; never trust proxy headers.
func Protect(h http.Handler, peers []string) http.Handler {
	allowed := make(map[string]bool, len(peers))
	for _, id := range peers {
		if id != "" {
			allowed[id] = true
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowed[centerservicetls.PeerID(r)] {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		h.ServeHTTP(w, r)
	})
}

func NetworkClient(base string, h *http.Client) (*Client, error) {
	u, err := centerservicetls.Origin(base)
	if err != nil || h == nil {
		return nil, errors.New("notify requires an authenticated HTTPS client and origin")
	}
	return &Client{base: u, http: h}, nil
}
