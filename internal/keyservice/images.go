package keyservice

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

type ImageAuthority interface {
	ImageAccess(context.Context, centerprotocol.ImageScope) (centerprotocol.ImageAccess, error)
}
type ImageRequest struct {
	Format int                       `json:"format,omitempty"`
	Scope  centerprotocol.ImageScope `json:"scope"`
	Count  int                       `json:"count"`
	Text   string                    `json:"text"`
}
type ImageGrant struct {
	Key  []byte                  `json:"key"`
	Ref  centerprotocol.ImageRef `json:"ref"`
	Text string                  `json:"text,omitempty"`
}

func ValidImageKey(name, job, state string) bool {
	return identifier.MatchString(name) && name != job && name != state
}

func (s *Service) imageKey(ctx context.Context, who Identity, user centerpolicy.Subject, op string, q ImageRequest) (out *ImageGrant, err error) {
	purpose := "denied"
	if who.Role != Viewer {
		user = centerpolicy.Subject{}
	}
	defer func() {
		slog.InfoContext(ctx, "image key access", "operation", op, "purpose", purpose, "role", who.Role, "node", who.Node, "issuer", user.Issuer, "subject", user.ID, "workspace", q.Scope.WorkspaceID, "agent", q.Scope.AgentID, "message_id", q.Scope.ID, "allowed", err == nil)
	}()
	if !q.Scope.Valid() || who.Role != Viewer && who.Role != Worker || op == "create-image-key" && who.Role != Viewer {
		return nil, ErrDenied
	}
	if !ValidImageKey(s.ImageKey, s.key, s.WorkspaceStateKey) || s.ImageAuthority == nil || s.vault == nil {
		return nil, ErrUnavailable
	}
	record, err := s.ImageAuthority.ImageAccess(ctx, q.Scope)
	if err != nil {
		if errors.Is(err, storeprotocol.ErrNotFound) {
			return nil, ErrDenied
		}
		return nil, ErrUnavailable
	}
	if who.Role == Viewer {
		purpose = "history-view"
		if user.ID == "" || user.Issuer == "" || user != record.Owner {
			return nil, ErrDenied
		}
	} else {
		purpose = "agent-inference"
		if who.Node == "" || record.Worker != who.Node || s.WorkspaceRegistry == nil {
			return nil, ErrDenied
		}
		node := centeridentity.Node{Role: centeridentity.Worker, ID: who.Node}
		current, e := s.WorkspaceRegistry.Binding(ctx, node)
		if e != nil {
			return nil, ErrUnavailable
		}
		if current.Node != node || !current.Enabled {
			return nil, ErrDenied
		}
	}
	ref, text := record.Ref, record.Text
	create := op == "create-image-key"
	if create {
		purpose = "upload"
		if record.Exists || !centerprotocol.ValidContent(q.Format, q.Count, q.Text) {
			return nil, ErrDenied
		}
		var id [16]byte
		rand.Read(id[:])
		ref = centerprotocol.ImageRef{Format: q.Format, Version: hex.EncodeToString(id[:]), Count: q.Count}
		text = q.Text
	} else if !record.Exists || !ref.Valid() || !centerprotocol.ValidContent(ref.Format, ref.Count, text) {
		return nil, ErrDenied
	}
	// Authenticate stable ownership, message version, count and caption, never a transient worker ID.
	material, _ := json.Marshal([]any{"image-dek-v2", record.Owner, q.Scope.AAD(ref, text)})
	binding := sha256.Sum256(material)
	if create {
		var payload [64]byte
		defer clear(payload[:])
		copy(payload[:32], binding[:])
		rand.Read(payload[32:])
		wrapped, e := s.vault.Wrap(ctx, s.ImageKey, binding[:], payload[:])
		if e != nil || len(wrapped) == 0 || len(wrapped) > 1536 {
			return nil, ErrUnavailable
		}
		ref.Wrapped = base64.StdEncoding.EncodeToString(wrapped)
		return &ImageGrant{Key: append([]byte(nil), payload[32:]...), Ref: ref}, nil
	}
	wrapped, e := base64.StdEncoding.DecodeString(ref.Wrapped)
	if e != nil || len(wrapped) == 0 {
		return nil, ErrDenied
	}
	payload, e := s.vault.Unwrap(ctx, s.ImageKey, binding[:], wrapped)
	if e != nil {
		return nil, e
	}
	defer clear(payload)
	if len(payload) != 64 || subtle.ConstantTimeCompare(binding[:], payload[:32]) != 1 {
		return nil, ErrDenied
	}
	return &ImageGrant{Key: append([]byte(nil), payload[32:]...), Ref: ref, Text: text}, nil
}

func (c *Client) CreateImageKey(ctx context.Context, user centerpolicy.Subject, q ImageRequest) (*ImageGrant, error) {
	return c.imageGrant(ctx, user, "create-image-key", q)
}
func (c *Client) OpenImageKey(ctx context.Context, user centerpolicy.Subject, scope centerprotocol.ImageScope) (*ImageGrant, error) {
	return c.imageGrant(ctx, user, "open-image-key", ImageRequest{Scope: scope})
}
func (c *Client) imageGrant(ctx context.Context, user centerpolicy.Subject, op string, q ImageRequest) (*ImageGrant, error) {
	r, err := c.call(ctx, op, apiRequest{User: user, Image: &q})
	if err != nil {
		return nil, err
	}
	if r.Image == nil || len(r.Image.Key) != 32 {
		return nil, ErrUnavailable
	}
	return r.Image, nil
}
