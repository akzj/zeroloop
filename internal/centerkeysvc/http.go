package centerkeysvc

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
)

type Identity struct{ Role, Node string }

const (
	Worker   = "worker"
	Executor = "executor"
	Viewer   = "viewer"
)

type Caller struct {
	Identity
	Token string
}

type apiRequest struct {
	User       centerpolicy.Subject
	Job        Job
	ContentRef string
	Envelope   centersecret.Envelope
	Output     []byte
	Approval   Request
	TicketID   string
	Approve    bool
}

type apiResponse struct {
	Output   []byte
	Envelope centersecret.Envelope
	Tickets  []Ticket
	Ticket   Ticket
	Release  Release
}

func (s *Service) Routes(callers []Caller) (http.Handler, error) {
	credentials := make(map[[32]byte]Identity)
	for _, c := range callers {
		hash := sha256.Sum256([]byte(c.Token))
		if len(c.Token) < 32 || strings.ContainsAny(c.Token, " \r\n\t") || credentials[hash].Role != "" {
			return nil, errors.New("invalid or duplicate Key Service credential")
		}
		if (c.Role == Viewer && c.Node != "") ||
			((c.Role == Worker || c.Role == Executor) && !identifier.MatchString(c.Node)) ||
			(c.Role != Viewer && c.Role != Worker && c.Role != Executor) {
			return nil, errors.New("invalid Key Service caller")
		}
		credentials[hash] = c.Identity
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/{operation}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		hash := sha256.Sum256([]byte(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
		var principal Identity
		for configured, p := range credentials {
			if subtle.ConstantTimeCompare(hash[:], configured[:]) == 1 && strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
				principal = p
			}
		}
		if principal.Role == "" {
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return
		}
		var q apiRequest
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 256<<10))
		dec.DisallowUnknownFields()
		if dec.Decode(&q) != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		operation := r.PathValue("operation")
		result, err := s.handle(r.Context(), principal, operation, q)
		switch operation {
		case "read", "read-input", "open-input", "open-snapshot", "submit", "collect", "decide":
			ticket, job := q.TicketID, q.Job.ID
			if operation == "submit" {
				ticket, job = q.Approval.TicketID, q.Approval.JobID
			}
			slog.InfoContext(r.Context(), "key service access", "operation", operation, "role", principal.Role,
				"node", principal.Node, "issuer", q.User.Issuer, "subject", q.User.ID, "job", job,
				"ticket", ticket, "approve", q.Approve, "allowed", err == nil)
		}
		if err != nil {
			status := http.StatusServiceUnavailable
			switch {
			case errors.Is(err, ErrDenied):
				status = http.StatusForbidden
			case errors.Is(err, ErrMissing):
				status = http.StatusNotFound
			}
			http.Error(w, http.StatusText(status), status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(result)
	})
	return mux, nil
}

func (s *Service) handle(ctx context.Context, principal Identity, operation string, q apiRequest) (apiResponse, error) {
	var r apiResponse
	var err error
	switch {
	case principal.Role == Worker && operation == "seal-input":
		r.Envelope, err = s.SealInput(ctx, principal.Node, q.Job, q.ContentRef, q.Output)
	case principal.Role == Executor && operation == "open-input":
		r.Output, err = s.OpenInput(ctx, principal.Node, q.Job.ID, q.ContentRef, q.Envelope)
	case principal.Role == Executor && operation == "seal-snapshot":
		r.Envelope, err = s.SealSnapshot(ctx, principal.Node, q.Job.ID, q.Output)
	case principal.Role == Worker && operation == "open-snapshot":
		r.Output, err = s.OpenSnapshot(ctx, principal.Node, q.Job, q.Envelope)
	case principal.Role == Executor && operation == "seal":
		r.Envelope, err = s.Seal(ctx, principal.Node, q.Job.ID, q.Output)
	case principal.Role == Worker && operation == "read":
		r.Output, err = s.Read(ctx, principal.Node, centerpolicy.Subject{}, q.Job)
	case principal.Role == Viewer && operation == "read-input":
		r.Output, err = s.ReadInput(ctx, q.User, q.Job)
	case principal.Role == Viewer && operation == "read":
		r.Output, err = s.Read(ctx, "", q.User, q.Job)
	case principal.Role == Executor && operation == "submit":
		err = s.Submit(ctx, principal.Node, q.Approval)
	case principal.Role == Executor && operation == "collect":
		r.Ticket, r.Release, err = s.Collect(ctx, principal.Node, q.TicketID)
	case principal.Role == Viewer && operation == "pending":
		r.Tickets = s.Pending(q.User)
	case principal.Role == Viewer && operation == "decide":
		err = s.Decide(ctx, q.User, q.TicketID, q.Approve)
	default:
		err = ErrDenied
	}
	return r, err
}

type Client struct {
	token string
	http  *http.Client
}

func NewClient(socket, token string) (*Client, error) {
	if !filepath.IsAbs(socket) || len(token) < 32 || strings.ContainsAny(token, " \r\n\t") {
		return nil, errors.New("Key Service requires absolute socket path and a service credential")
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	return &Client{token: token, http: &http.Client{Transport: transport, Timeout: 12 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func (c *Client) Close() { c.http.CloseIdleConnections() }

func (c *Client) call(ctx context.Context, operation string, q apiRequest) (apiResponse, error) {
	var out apiResponse
	body, err := json.Marshal(q)
	if err != nil {
		return out, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://key-service/v1/"+operation, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return out, fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
		err = json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&out)
	case http.StatusForbidden, http.StatusUnauthorized:
		err = ErrDenied
	case http.StatusNotFound:
		err = ErrMissing
	default:
		err = fmt.Errorf("%w: HTTP %d", ErrUnavailable, res.StatusCode)
	}
	return out, err
}

func (c *Client) SealInput(ctx context.Context, job Job, ref string, data []byte) (centersecret.Envelope, error) {
	result, err := c.call(ctx, "seal-input", apiRequest{Job: job, ContentRef: ref, Output: data})
	return result.Envelope, err
}

func (c *Client) OpenInput(ctx context.Context, id, ref string, env centersecret.Envelope) ([]byte, error) {
	result, err := c.call(ctx, "open-input", apiRequest{Job: Job{ID: id}, ContentRef: ref, Envelope: env})
	return result.Output, err
}

func (c *Client) SealSnapshot(ctx context.Context, id string, data []byte) (centersecret.Envelope, error) {
	result, err := c.call(ctx, "seal-snapshot", apiRequest{Job: Job{ID: id}, Output: data})
	return result.Envelope, err
}

func (c *Client) OpenSnapshot(ctx context.Context, job Job, env centersecret.Envelope) ([]byte, error) {
	result, err := c.call(ctx, "open-snapshot", apiRequest{Job: job, Envelope: env})
	return result.Output, err
}

func (c *Client) Seal(ctx context.Context, id string, output []byte) (centersecret.Envelope, error) {
	r, err := c.call(ctx, "seal", apiRequest{Job: Job{ID: id}, Output: output})
	return r.Envelope, err
}

func (c *Client) ReadInput(ctx context.Context, user centerpolicy.Subject, job Job) ([]byte, error) {
	result, err := c.call(ctx, "read-input", apiRequest{User: user, Job: job})
	return result.Output, err
}

func (c *Client) Read(ctx context.Context, user centerpolicy.Subject, job Job) ([]byte, error) {
	r, err := c.call(ctx, "read", apiRequest{User: user, Job: job})
	return r.Output, err
}

func (c *Client) Submit(ctx context.Context, q Request) error {
	_, err := c.call(ctx, "submit", apiRequest{Approval: q})
	return err
}

func (c *Client) Collect(ctx context.Context, ticket string) (Ticket, Release, error) {
	r, err := c.call(ctx, "collect", apiRequest{TicketID: ticket})
	return r.Ticket, r.Release, err
}

func (c *Client) Pending(ctx context.Context, user centerpolicy.Subject) ([]Ticket, error) {
	r, err := c.call(ctx, "pending", apiRequest{User: user})
	return r.Tickets, err
}

func (c *Client) Decide(ctx context.Context, user centerpolicy.Subject, ticket string, approve bool) error {
	_, err := c.call(ctx, "decide", apiRequest{User: user, TicketID: ticket, Approve: approve})
	return err
}
