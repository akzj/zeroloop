package keyservice

import (
	"context"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
)

const MaxPreviewBytes = 128 << 10

// Offset counts UTF-8 bytes before Delta. Each assistant output item has
// a fresh Attempt, so a retry can never extend an earlier item's text.
type PreviewCursor struct {
	Attempt string `json:"attempt"`
	Offset  int    `json:"offset"`
}

func (c PreviewCursor) Valid() bool {
	return taskID.MatchString(c.Attempt) && c.Offset >= 0 && c.Offset <= MaxPreviewBytes
}

type ReplyPreview struct {
	centerprotocol.ChatRef
	PreviewCursor
	Delta string `json:"delta,omitempty"`
	Clear bool   `json:"clear,omitempty"`
}

type previewCache struct {
	sync.Mutex
	entries map[centerprotocol.ChatRef]*previewEntry
}
type previewEntry struct {
	attempt string
	owner   centerpolicy.Subject
	worker  string
	draft   strings.Builder
	expiry  *time.Timer
}

func (s *Service) replyPreview(ctx context.Context, who Identity, user centerpolicy.Subject, p ReplyPreview) (*ReplyPreview, error) {
	scope := centerprotocol.ImageScope{ChatRef: p.ChatRef, ID: "preview"}
	if who.Role == Worker && (!p.Valid() || len(p.Delta) > MaxPreviewBytes-p.Offset || p.Clear && p.Delta != "") {
		return nil, ErrDenied
	}
	access, err := s.messageAccess(ctx, who, user, scope)
	if err != nil {
		return nil, err
	}
	c := &s.previews
	c.Lock()
	defer c.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ref := p.ChatRef
	e := c.entries[ref]
	if who.Role == Viewer {
		if e == nil || e.owner != user || e.worker != access.Worker {
			return nil, nil
		}
		text := e.draft.String()
		start := p.Offset
		if p.Attempt != e.attempt || start < 0 || start > len(text) || start < len(text) && !utf8.RuneStart(text[start]) {
			start = 0
		}
		return &ReplyPreview{ChatRef: ref, PreviewCursor: PreviewCursor{e.attempt, start}, Delta: text[start:]}, nil
	}

	// The acknowledgement always reports the next byte needed, even for a
	// duplicate, a gap, or an empty probe after losing a previous receipt.
	ack := &ReplyPreview{ChatRef: ref, PreviewCursor: PreviewCursor{Attempt: p.Attempt}}
	same := e != nil && e.attempt == p.Attempt && e.owner == access.Owner && e.worker == who.Node
	if p.Clear {
		if same {
			e.expiry.Stop()
			delete(c.entries, ref)
		}
		return ack, nil
	}
	if !same {
		if p.Offset != 0 || p.Delta == "" {
			return ack, nil
		}
		if e != nil {
			e.expiry.Stop()
		} else if len(c.entries) >= 256 {
			return nil, ErrUnavailable
		}
		if c.entries == nil {
			c.entries = make(map[centerprotocol.ChatRef]*previewEntry)
		}
		e = &previewEntry{attempt: p.Attempt, owner: access.Owner, worker: who.Node}
		c.entries[ref] = e
	}
	if e.draft.Len() == p.Offset {
		e.draft.WriteString(p.Delta)
	}
	ack.Offset = e.draft.Len()
	if e.expiry != nil {
		e.expiry.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(15*time.Second, func() {
		c.Lock()
		defer c.Unlock()
		if c.entries[ref] == e && e.expiry == timer {
			delete(c.entries, ref)
		}
	})
	e.expiry = timer
	return ack, nil
}

func (c *Client) PublishPreview(ctx context.Context, p ReplyPreview) (int, error) {
	r, err := c.call(ctx, "publish-preview", apiRequest{Preview: &p})
	if err != nil {
		return 0, err
	}
	if r.Preview == nil || r.Preview.Attempt != p.Attempt || !r.Preview.Valid() {
		return 0, ErrUnavailable
	}
	return r.Preview.Offset, nil
}
func (c *Client) ReadPreview(ctx context.Context, user centerpolicy.Subject, ref centerprotocol.ChatRef, cursor PreviewCursor) (*ReplyPreview, error) {
	r, err := c.call(ctx, "read-preview", apiRequest{User: user, Preview: &ReplyPreview{ChatRef: ref, PreviewCursor: cursor}})
	return r.Preview, err
}
