package keyservice

import (
	"bytes"
	"context"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
)

// A preview key never opens a stored message. No text or blocks pass here.
type previewCache struct {
	sync.Mutex
	entries map[centerprotocol.ImageScope]*previewKey
}

type previewKey struct {
	owner   centerpolicy.Subject
	worker  string
	key     []byte
	expiry  *time.Timer
	expires time.Time
}

func (s *Service) previewKey(ctx context.Context, who Identity, user centerpolicy.Subject, scope centerprotocol.ImageScope, key []byte) ([]byte, error) {
	access, err := s.messageAccess(ctx, who, user, scope)
	if err != nil {
		return nil, err
	}
	c := &s.previews
	c.Lock()
	defer c.Unlock()
	old := c.entries[scope]
	if who.Role == Viewer {
		if old == nil || old.owner != user || old.worker != access.Worker || !time.Now().Before(old.expires) {
			return nil, ErrDenied
		}
		return bytes.Clone(old.key), nil
	}
	if who.Role != Worker || len(key) != 32 {
		return nil, ErrDenied
	}
	if old != nil {
		if old.worker != who.Node || old.owner != access.Owner || !bytes.Equal(key, old.key) {
			return nil, ErrDenied
		}
		old.expiry.Stop()
		clear(old.key)
	} else if len(c.entries) >= 4096 {
		return nil, ErrUnavailable
	}
	if c.entries == nil {
		c.entries = make(map[centerprotocol.ImageScope]*previewKey)
	}
	e := &previewKey{owner: access.Owner, worker: who.Node, key: bytes.Clone(key), expires: time.Now().Add(time.Minute)}
	c.entries[scope] = e
	e.expiry = time.AfterFunc(time.Minute, func() {
		c.Lock()
		defer c.Unlock()
		if c.entries[scope] == e {
			clear(e.key)
			delete(c.entries, scope)
		}
	})
	return nil, nil
}

func (c *Client) RegisterPreviewKey(ctx context.Context, scope centerprotocol.ImageScope, key []byte) error {
	_, err := c.call(ctx, "register-preview-key", apiRequest{Preview: &scope, Output: key})
	return err
}

func (c *Client) ReadPreviewKey(ctx context.Context, user centerpolicy.Subject, scope centerprotocol.ImageScope) ([]byte, error) {
	r, err := c.call(ctx, "read-preview-key", apiRequest{User: user, Preview: &scope})
	if err != nil {
		return nil, err
	}
	if len(r.Output) != 32 {
		return nil, ErrUnavailable
	}
	return r.Output, nil
}
