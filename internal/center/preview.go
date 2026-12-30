package center

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/protocol"
)

// Drafts belong to a bound worker and owner, never to a socket. Only
// authenticated ciphertext is retained. Readers share immutable blocks.
type previewBroker struct {
	mu       sync.Mutex
	drafts   map[centerprotocol.ChatRef]*draft
	watchers map[centerprotocol.ChatRef]wakeGroup
}

type draft struct {
	owner           centerpolicy.Subject
	worker, attempt string
	blocks          []centerprotocol.PreviewBlock
	length          int
	expiry          *time.Timer
}

func (b *previewBroker) receiver(store *storeclient.Client) func(context.Context, string, centerprotocol.PreviewBlock) (int, error) {
	return func(ctx context.Context, worker string, p centerprotocol.PreviewBlock) (int, error) {
		owner, err := store.ResolveAgentOwner(ctx, p.ChatRef, worker)
		if err != nil {
			return 0, err
		}
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		return b.append(owner, worker, p)
	}
}

func (b *previewBroker) append(owner centerpolicy.Subject, worker string, p centerprotocol.PreviewBlock) (int, error) {
	if !p.Valid() {
		return 0, errors.New("invalid draft block")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	ref := p.ChatRef
	d := b.drafts[ref]
	same := d != nil && d.owner == owner && d.worker == worker && d.attempt == p.Attempt
	if p.Clear {
		if same {
			d.expiry.Stop()
			delete(b.drafts, ref)
			b.watchers[ref].wake()
		}
		return 0, nil
	}
	if !same {
		if p.Offset != 0 || p.Size() == 0 {
			return 0, nil
		}
		if d != nil {
			d.expiry.Stop()
		} else if len(b.drafts) >= 256 {
			return 0, errors.New("draft cache full")
		}
		if b.drafts == nil {
			b.drafts = make(map[centerprotocol.ChatRef]*draft)
		}
		d = &draft{owner: owner, worker: worker, attempt: p.Attempt}
		b.drafts[ref] = d
	}
	if p.Offset == d.length && p.Size() > 0 {
		if len(d.blocks) >= centerprotocol.MaxPreviewBlocks {
			return d.length, errors.New("draft block limit reached")
		}
		d.blocks = append(d.blocks, p)
		d.length += p.Size()
		b.watchers[ref].wake()
	}
	if d.expiry != nil {
		d.expiry.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(15*time.Second, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.drafts[ref] == d && d.expiry == timer {
			delete(b.drafts, ref)
			b.watchers[ref].wake()
		}
	})
	d.expiry = timer
	return d.length, nil
}

func (b *previewBroker) subscribe(ref centerprotocol.ChatRef) (<-chan struct{}, func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.watchers == nil {
		b.watchers = make(map[centerprotocol.ChatRef]wakeGroup)
	}
	if b.watchers[ref] == nil {
		b.watchers[ref] = make(wakeGroup)
	}
	ch := make(chan struct{}, 1)
	b.watchers[ref][ch] = struct{}{}
	return ch, func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		delete(b.watchers[ref], ch)
		if len(b.watchers[ref]) == 0 {
			delete(b.watchers, ref)
		}
	}
}

func (b *previewBroker) after(owner centerpolicy.Subject, worker string, ref centerprotocol.ChatRef, c centerprotocol.PreviewCursor) []centerprotocol.PreviewBlock {
	b.mu.Lock()
	defer b.mu.Unlock()
	d := b.drafts[ref]
	if d == nil || d.owner != owner || d.worker != worker {
		return nil
	}
	if d.attempt == c.Attempt {
		if c.Offset == d.length {
			return []centerprotocol.PreviewBlock{}
		}
		i, ok := slices.BinarySearchFunc(d.blocks, c.Offset, func(p centerprotocol.PreviewBlock, n int) int { return p.Offset - n })
		if ok {
			return slices.Clone(d.blocks[i:])
		}
	}
	// Re-encryption after cache loss can change the block boundaries.
	return slices.Clone(d.blocks)
}

func previewCursor(raw string) (centerprotocol.PreviewCursor, error) {
	var c centerprotocol.PreviewCursor
	if raw == "" {
		return c, nil
	}
	q, err := url.ParseQuery(raw)
	n, parseErr := strconv.Atoi(q.Get("offset"))
	c = centerprotocol.PreviewCursor{Attempt: q.Get("attempt"), Offset: n}
	if err != nil || parseErr != nil || len(q) != 2 || len(q["attempt"]) != 1 || len(q["offset"]) != 1 || !c.Valid() {
		return c, errors.New("invalid preview cursor")
	}
	return c, nil
}

func (b *previewBroker) stream(web *centeroidc.Web, store *storeclient.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, ok := chatSessionUser(web, w, r)
		if !ok {
			return
		}
		ref := centerprotocol.ChatRef{WorkspaceID: r.PathValue("ws"), AgentID: r.PathValue("agent")}
		cursor, err := previewCursor(r.URL.RawQuery)
		if err != nil || !chatID.MatchString(ref.WorkspaceID) || !chatID.MatchString(ref.AgentID) {
			http.Error(w, "invalid preview subscription", 400)
			return
		}
		wake, stop := b.subscribe(ref)
		defer stop()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Accel-Buffering", "no")
		rc := http.NewResponseController(w)
		first := true
		for {
			route, err := store.ResolveWorkspaceContext(r.Context(), owner, ref.WorkspaceID)
			if err != nil || !slices.Contains(route.Agents, protocol.AgentID(ref.AgentID)) {
				if first {
					http.NotFound(w, r)
				}
				return
			}
			current, err := web.User(r)
			if err != nil || current != owner {
				if first {
					http.Error(w, "session ended", 401)
				}
				return
			}
			if first {
				w.Header().Set("Content-Type", "text/event-stream")
			}
			blocks := b.after(owner, route.WorkerID, ref, cursor)
			if blocks == nil {
				blocks = []centerprotocol.PreviewBlock{{Clear: true}}
			} else if len(blocks) == 0 {
				// Confirm a successful resume without resending a block.
				blocks = []centerprotocol.PreviewBlock{{PreviewCursor: cursor}}
			}
			if err := rc.SetWriteDeadline(time.Now().Add(5 * time.Second)); err != nil {
				return
			}
			for _, p := range blocks {
				raw, _ := json.Marshal(p)
				if _, err := fmt.Fprintf(w, "data: %s\n\n", raw); err != nil {
					return
				}
				cursor = p.PreviewCursor
				cursor.Offset += p.Size()
			}
			if rc.Flush() != nil {
				return
			}
			_ = rc.SetWriteDeadline(time.Time{})
			first = false
			select {
			case <-r.Context().Done():
				return
			case <-wake:
			case <-time.After(8 * time.Second):
			}
		}
	}
}
