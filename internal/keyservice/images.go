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
	Committed bool                    `json:"committed,omitempty"`
	Key       []byte                  `json:"key"`
	Ref       centerprotocol.ImageRef `json:"ref"`
	Text      string                  `json:"text,omitempty"`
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
	if !q.Scope.Valid() || who.Role != Viewer && who.Role != Worker || op == "create-image-key" && who.Role != Viewer || op == "create-reply-key" && who.Role != Worker {
		return nil, ErrDenied
	}
	if !ValidImageKey(s.ImageKey, s.key, s.WorkspaceStateKey) || s.ImageAuthority == nil || s.vault == nil {
		return nil, ErrUnavailable
	}
	purpose = "history-view"
	if who.Role == Worker {
		purpose = "agent-inference"
	}
	record, err := s.messageAccess(ctx, who, user, q.Scope)
	if err != nil {
		return nil, err
	}
	ref, text := record.Ref, record.Text
	create := op == "create-image-key" || op == "create-reply-key"
	if create {
		purpose = "upload"
		direction := centerprotocol.ChatUser
		if who.Role == Worker {
			direction = centerprotocol.ChatAssistant
			purpose = "agent-reply"
			if q.Count != 0 {
				return nil, ErrDenied
			}
			if record.Exists && record.Ref.Valid() && record.Ref.Direction == direction {
				return &ImageGrant{Committed: true}, nil
			}
		}
		if record.Exists || !centerprotocol.ValidContent(q.Format, q.Count, q.Text) {
			return nil, ErrDenied
		}
		var id [16]byte
		rand.Read(id[:])
		ref = centerprotocol.ImageRef{Direction: direction, Format: q.Format, Version: hex.EncodeToString(id[:]), Count: q.Count}
		text = q.Text
	} else if who.Role == Worker && ref.Direction != centerprotocol.ChatUser || !record.Exists || !ref.Valid() || !centerprotocol.ValidContent(ref.Format, ref.Count, text) {
		return nil, ErrDenied
	}
	// Authenticate stable ownership, message version, direction and count, never a transient worker ID.
	material, _ := json.Marshal([]any{"message-dek-v4", record.Owner, q.Scope.AAD(ref)})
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
	if r.Image != nil && r.Image.Committed && op == "create-reply-key" {
		return r.Image, nil
	}
	if r.Image == nil || len(r.Image.Key) != 32 {
		return nil, ErrUnavailable
	}
	return r.Image, nil
}

func (c *Client) CreateReplyKey(ctx context.Context, scope centerprotocol.ImageScope) (*ImageGrant, error) {
	return c.imageGrant(ctx, centerpolicy.Subject{}, "create-reply-key", ImageRequest{Scope: scope, Format: centerprotocol.SealedMessageFormat})
}

func (s *Service) messageAccess(ctx context.Context, who Identity, user centerpolicy.Subject, scope centerprotocol.ImageScope) (centerprotocol.ImageAccess, error) {
	if !scope.Valid() || (who.Role != Viewer && who.Role != Worker) || s.ImageAuthority == nil {
		return centerprotocol.ImageAccess{}, ErrDenied
	}
	record, err := s.ImageAuthority.ImageAccess(ctx, scope)
	if err != nil {
		if errors.Is(err, storeprotocol.ErrNotFound) {
			return centerprotocol.ImageAccess{}, ErrDenied
		}
		return centerprotocol.ImageAccess{}, ErrUnavailable
	}
	if who.Role == Viewer {
		if user.ID == "" || user.Issuer == "" || user != record.Owner {
			return centerprotocol.ImageAccess{}, ErrDenied
		}
	} else {
		if who.Node == "" || record.Worker != who.Node || s.WorkspaceRegistry == nil {
			return centerprotocol.ImageAccess{}, ErrDenied
		}
		node := centeridentity.Node{Role: centeridentity.Worker, ID: who.Node}
		current, e := s.WorkspaceRegistry.Binding(ctx, node)
		if e != nil {
			return centerprotocol.ImageAccess{}, ErrUnavailable
		}
		if current.Node != node || !current.Enabled {
			return centerprotocol.ImageAccess{}, ErrDenied
		}
	}
	return record, nil
}
