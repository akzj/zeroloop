package keyservice

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centerservicetls"
)

type Client struct {
	base  string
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
	return &Client{base: "http://key-service", token: token, http: &http.Client{Transport: transport, Timeout: 12 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func Connect(socket, network, token string) (*Client, error) {
	if (socket == "") == (network == "") {
		return nil, errors.New("configure exactly one Key Service socket or network config")
	}
	if network == "" {
		return NewClient(socket, token)
	}
	base, client, err := centerservicetls.Dial(network, 12*time.Second)
	if err != nil {
		return nil, err
	}
	return &Client{base: base, http: client}, nil
}

func (c *Client) Close() { c.http.CloseIdleConnections() }

func (c *Client) CreateWorkspaceStateKey(ctx context.Context, workspace string) (dek, edk []byte, err error) {
	r, err := c.call(ctx, "create-workspace-state-key", apiRequest{Workspace: workspace})
	return r.Output, r.WrappedKey, err
}

func (c *Client) OpenWorkspaceStateKey(ctx context.Context, workspace string, edk []byte) ([]byte, error) {
	r, err := c.call(ctx, "open-workspace-state-key", apiRequest{Workspace: workspace, WrappedKey: edk})
	return r.Output, err
}

func (c *Client) call(ctx context.Context, operation string, q apiRequest) (apiResponse, error) {
	var out apiResponse
	body, err := json.Marshal(q)
	if err != nil {
		return out, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/v1/"+operation, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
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

// Deprecated: use SealFinalOutput.
func (c *Client) Seal(ctx context.Context, id string, output []byte) (centersecret.Envelope, error) {
	return c.SealFinalOutput(ctx, id, output)
}

// SealFinalOutput returns an envelope; it does not commit the job result.
func (c *Client) SealFinalOutput(ctx context.Context, id string, output []byte) (centersecret.Envelope, error) {
	r, err := c.call(ctx, "seal", apiRequest{Job: Job{ID: id}, Output: output})
	return r.Envelope, err
}

// Deprecated: use GetJobOutputView.
func (c *Client) ReadOwnerOutput(ctx context.Context, user centerpolicy.Subject, job Job) (OwnerOutput, error) {
	return c.GetJobOutputView(ctx, user, job)
}

// GetJobOutputView returns the viewer-visible output and job state, including snapshots or no output.
func (c *Client) GetJobOutputView(ctx context.Context, user centerpolicy.Subject, job Job) (OwnerOutput, error) {
	r, err := c.call(ctx, "read-owner-output", apiRequest{User: user, Job: job})
	if err != nil {
		return OwnerOutput{}, err
	}
	if r.OwnerOutput == nil {
		return OwnerOutput{}, ErrUnavailable
	}
	return *r.OwnerOutput, nil
}

func (c *Client) ReadInput(ctx context.Context, user centerpolicy.Subject, job Job) ([]byte, error) {
	result, err := c.call(ctx, "read-input", apiRequest{User: user, Job: job})
	return result.Output, err
}

// Deprecated: use ReadFinalOutput.
func (c *Client) Read(ctx context.Context, user centerpolicy.Subject, job Job) ([]byte, error) {
	return c.ReadFinalOutput(ctx, user, job)
}

// ReadFinalOutput reads only the final result, never a snapshot.
func (c *Client) ReadFinalOutput(ctx context.Context, user centerpolicy.Subject, job Job) ([]byte, error) {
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

func (c *Client) Register(ctx context.Context, job Job) error {
	_, err := c.call(ctx, "register", apiRequest{Job: job})
	return err
}

func (c *Client) SubmitFor(ctx context.Context, node string, q Request) error {
	_, err := c.call(ctx, "submit", apiRequest{Node: node, Approval: q})
	return err
}

type Collection struct {
	Ticket  Ticket
	Release Release
}

func (c *Client) CollectFor(ctx context.Context, node, ticket string) (Collection, error) {
	r, err := c.call(ctx, "collect", apiRequest{Node: node, TicketID: ticket})
	return Collection{r.Ticket, r.Release}, err
}
