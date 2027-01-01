package jsonstore

import (
	"context"
	"sort"

	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/protocol"
)

const pageSize = 64

// A page covers up to 4096 messages. Its anchor is the last visible reply
// through this page, including a reply in an earlier page if necessary.
type pageRef struct {
	Key     string      `json:"key"`
	Through history.Seq `json:"through"`
	Anchor  string      `json:"anchor,omitempty"`
}

func (r *record) pageStart(i int) history.Seq {
	if i == 0 {
		return 0
	}
	return r.Pages[i-1].Through
}

func (r *record) anchor() string {
	for i := len(r.Segments) - 1; i >= 0; i-- {
		part := r.Segments[i]
		if n := len(part.Replies); n != 0 {
			return replyID(protocol.AgentRef{WorkspaceID: r.Ref.WorkspaceID, AgentID: part.Owner}, part.Replies[n-1])
		}
	}
	if n := len(r.Pages); n > 0 {
		return r.Pages[n-1].Anchor
	}
	return ""
}

func validSegments(parts []segment, start history.Seq) bool {
	for _, part := range parts {
		if part.Through <= start || part.Through-start > 64 || part.Owner == "" {
			return false
		}
		prev := start
		for _, seq := range part.Replies {
			if seq <= prev || seq > part.Through {
				return false
			}
			prev = seq
		}
		start = part.Through
	}
	return true
}

func (s *Store) freezePage(ctx context.Context, r *record) error {
	if len(r.Segments) < pageSize {
		return nil
	}
	key, err := s.putObject(ctx, historyObject{Ref: r.Ref, Index: r.Segments})
	if err != nil {
		return err
	}
	r.Pages = append(r.Pages, pageRef{Key: key, Through: r.sealedThrough(), Anchor: r.anchor()})
	r.Segments = nil
	return nil
}

// The last logical page is the inline index tail.
func (s *Store) page(ctx context.Context, r *record, i int) ([]segment, error) {
	if i == len(r.Pages) {
		return r.Segments, nil
	}
	p := r.Pages[i]
	obj, err := s.object(ctx, r.Ref.WorkspaceID, p.Key)
	if err != nil {
		return nil, err
	}
	parts := obj.Index
	if len(parts) != pageSize || parts[len(parts)-1].Through != p.Through || !validSegments(parts, r.pageStart(i)) {
		return nil, protocol.ErrInvalid
	}
	return parts, nil
}

// Cache only the current page, without materializing indexes for omitted spans.
type segmentCursor struct {
	page  int
	parts []segment
}

func (c *segmentCursor) find(ctx context.Context, s *Store, r *record, after history.Seq) (segment, history.Seq, error) {
	p := sort.Search(len(r.Pages), func(i int) bool { return r.Pages[i].Through > after })
	if c.parts == nil || c.page != p {
		parts, err := s.page(ctx, r, p)
		if err != nil {
			return segment{}, 0, err
		}
		c.page, c.parts = p, parts
	}
	i := sort.Search(len(c.parts), func(i int) bool { return c.parts[i].Through > after })
	if i == len(c.parts) {
		return segment{}, 0, protocol.ErrInvalid
	}
	start := r.pageStart(p)
	if i > 0 {
		start = c.parts[i-1].Through
	}
	return c.parts[i], start, nil
}

// Search recent replies first. Complete preceding pages stay shared.
func (s *Store) branchPage(ctx context.Context, r *record, id string) (int, []segment, history.Seq, error) {
	for i := len(r.Pages); i >= 0; i-- {
		parts, err := s.page(ctx, r, i)
		if err != nil {
			return 0, nil, 0, err
		}
		for _, part := range parts {
			if part.Owner != r.Ref.AgentID {
				continue
			}
			for _, seq := range part.Replies {
				if replyID(r.Ref, seq) == id {
					return i, parts, seq, nil
				}
			}
		}
	}
	return 0, nil, 0, protocol.ErrNotFound
}
