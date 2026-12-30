package keyservice

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centerservicetls"
)

type Identity struct{ Role, Node string }

const (
	Worker    = "worker"
	Executor  = "executor"
	Viewer    = "viewer"
	Authority = "authority"
)

type Caller struct {
	Identity
	Token string
}

type apiRequest struct {
	Preview    *centerprotocol.ImageScope `json:",omitempty"`
	Image      *ImageRequest              `json:",omitempty"`
	Workspace  string                     `json:",omitempty"`
	WrappedKey []byte                     `json:",omitempty"`
	Node       string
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
	Image         *ImageGrant   `json:",omitempty"`
	ReleaseStatus ReleaseStatus `json:",omitempty"`
	OwnerOutput   *OwnerOutput  `json:",omitempty"`
	WrappedKey    []byte        `json:",omitempty"`
	Output        []byte
	Envelope      centersecret.Envelope
	Tickets       []Ticket
	Ticket        Ticket
	Release       Release
}

func (s *Service) Routes(callers []Caller) (http.Handler, error) {
	credentials := make(map[[32]byte]Identity)
	for _, c := range callers {
		hash := sha256.Sum256([]byte(c.Token))
		if len(c.Token) < 32 || strings.ContainsAny(c.Token, " \r\n\t") || credentials[hash].Role != "" {
			return nil, errors.New("invalid or duplicate Key Service credential")
		}
		if ((c.Role == Viewer || c.Role == Authority) && c.Node != "") ||
			((c.Role == Worker || c.Role == Executor) && !identifier.MatchString(c.Node)) ||
			(c.Role != Viewer && c.Role != Worker && c.Role != Executor && c.Role != Authority) {
			return nil, errors.New("invalid Key Service caller")
		}
		credentials[hash] = c.Identity
	}
	return s.routes(func(r *http.Request) Identity {
		hash := sha256.Sum256([]byte(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")))
		var principal Identity
		for configured, p := range credentials {
			if subtle.ConstantTimeCompare(hash[:], configured[:]) == 1 && strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
				principal = p
			}
		}
		return principal
	}), nil
}

// NetworkRoutes authenticates caller roles from verified service certificates.
// Worker certificates are bound to one node ID in the receiving service config.
func (s *Service) NetworkRoutes(peers map[string]string) (http.Handler, error) {
	identities := make(map[string]Identity, len(peers))
	for uri, role := range peers {
		kind, node, _ := strings.Cut(role, ":")
		if (kind == Worker && !identifier.MatchString(node)) ||
			((kind == Viewer || kind == Authority) && role != kind) ||
			(kind != Worker && kind != Viewer && kind != Authority) {
			return nil, errors.New("invalid Key Service network role")
		}
		identities[uri] = Identity{Role: kind, Node: node}
	}
	return s.routes(func(r *http.Request) Identity {
		return identities[centerservicetls.PeerID(r)]
	}), nil
}

func (s *Service) routes(authenticate func(*http.Request) Identity) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/{operation}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		principal := authenticate(r)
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
		if q.Preview != nil {
			defer clear(q.Output)
			defer clear(result.Output)
		}
		if result.Image != nil {
			defer clear(result.Image.Key)
		}
		switch operation {
		case "read-preview-key", "register-preview-key":
			if q.Preview != nil {
				slog.InfoContext(r.Context(), "preview key access", "operation", operation, "role", principal.Role, "node", principal.Node, "issuer", q.User.Issuer, "subject", q.User.ID, "workspace", q.Preview.WorkspaceID, "agent", q.Preview.AgentID, "allowed", err == nil)
			}
		case "create-workspace-state-key", "open-workspace-state-key":
			slog.InfoContext(r.Context(), "workspace state key access", "operation", operation,
				"role", principal.Role, "node", principal.Node, "workspace", q.Workspace, "allowed", err == nil)
		case "read", "read-input", "read-owner-output", "open-input", "open-snapshot", "submit", "collect", "get-release-status", "decide":
			ticket, job := q.TicketID, q.Job.ID
			node := principal.Node
			if principal.Role == Authority {
				node = q.Node
			}
			if operation == "submit" {
				ticket, job = q.Approval.TicketID, q.Approval.JobID
			}
			slog.InfoContext(r.Context(), "key service access", "operation", operation, "role", principal.Role,
				"node", node, "issuer", q.User.Issuer, "subject", q.User.ID, "job", job,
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
	return mux
}

func (s *Service) handle(ctx context.Context, principal Identity, operation string, q apiRequest) (apiResponse, error) {
	var r apiResponse
	var err error
	switch {
	case q.Preview != nil && ((principal.Role == Worker && operation == "register-preview-key") || (principal.Role == Viewer && operation == "read-preview-key")):
		r.Output, err = s.previewKey(ctx, principal, q.User, *q.Preview, q.Output)
	case operation == "create-image-key" || operation == "create-reply-key" || operation == "open-image-key":
		var req ImageRequest
		if q.Image != nil {
			req = *q.Image
		}
		r.Image, err = s.imageKey(ctx, principal, q.User, operation, req)
	case principal.Role == Worker && operation == "create-workspace-state-key":
		r.Output, r.WrappedKey, err = s.createWorkspaceStateKey(ctx, principal.Node, q.Workspace)
	case principal.Role == Worker && operation == "open-workspace-state-key":
		r.Output, err = s.openWorkspaceStateKey(ctx, principal.Node, q.Workspace, q.WrappedKey)
	case principal.Role == Worker && operation == "register":
		err = s.Register(ctx, principal.Node, q.Job)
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
	case principal.Role == Viewer && operation == "read-owner-output":
		output, readErr := s.ReadOwnerOutput(ctx, q.User, q.Job)
		r.OwnerOutput, err = &output, readErr
	case principal.Role == Viewer && operation == "read-input":
		r.Output, err = s.ReadInput(ctx, q.User, q.Job)
	case principal.Role == Viewer && operation == "read":
		r.Output, err = s.Read(ctx, "", q.User, q.Job)
	case principal.Role == Authority && operation == "submit":
		err = s.Submit(ctx, q.Node, q.Approval)
	case principal.Role == Executor && operation == "submit":
		err = s.Submit(ctx, principal.Node, q.Approval)
	case principal.Role == Authority && operation == "get-release-status":
		r.ReleaseStatus, err = s.GetReleaseStatus(ctx, q.Node, q.TicketID)
	case principal.Role == Executor && operation == "get-release-status":
		r.ReleaseStatus, err = s.GetReleaseStatus(ctx, principal.Node, q.TicketID)
	case principal.Role == Authority && operation == "collect":
		r.Ticket, r.Release, err = s.Collect(ctx, q.Node, q.TicketID)
	case principal.Role == Executor && operation == "collect":
		r.Ticket, r.Release, err = s.Collect(ctx, principal.Node, q.TicketID)
	case principal.Role == Viewer && operation == "pending":
		r.Tickets, err = s.Pending(ctx, q.User)
	case principal.Role == Viewer && operation == "decide":
		err = s.Decide(ctx, q.User, q.TicketID, q.Approve)
	default:
		err = ErrDenied
	}
	return r, err
}
