package jsonstore

import (
	"context"
	"sort"

	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/protocol"
)

// A page may straddle several compactions at the same history position.
// Last includes the snapshot key so a fork at a page boundary needs no scan.
type snapshotPage struct {
	Key   string      `json:"key"`
	First history.Seq `json:"first"`
	Last  snapshotRef `json:"last"`
}

func (r *record) latestSnapshot() snapshotRef {
	if n := len(r.Snapshots); n != 0 {
		return r.Snapshots[n-1]
	}
	if n := len(r.SnapshotPages); n != 0 {
		return r.SnapshotPages[n-1].Last
	}
	return snapshotRef{}
}

func validSnapshots(prev snapshotRef, refs []snapshotRef) bool {
	for _, ref := range refs {
		version := prev.Version
		if !ref.Derived {
			version++
		}
		if len(ref.Key) != 64 || ref.Version != version || ref.Through < prev.Through {
			return false
		}
		prev = ref
	}
	return true
}

func (r *record) validTimeline() bool {
	var prev snapshotRef
	for _, p := range r.SnapshotPages {
		if len(p.Key) != 64 || len(p.Last.Key) != 64 || p.First < prev.Through || p.First > p.Last.Through || p.Last.Version < prev.Version || p.Last.Version-prev.Version > pageSize {
			return false
		}
		prev = p.Last
	}
	if len(r.Snapshots) >= pageSize || !validSnapshots(prev, r.Snapshots) {
		return false
	}
	last := r.latestSnapshot()
	cp := r.Checkpoint
	if last.Version != cp.ContextVersion || last.Through > cp.HistoryThrough {
		return false
	}
	if last.Key == "" {
		return cp.SnapshotRef == nil
	}
	return cp.SnapshotRef != nil && cp.SnapshotRef.Key == last.Key && cp.SnapshotRef.Through == last.Through
}

func (s *Store) appendSnapshot(ctx context.Context, r *record, ref snapshotRef) error {
	r.Snapshots = append(r.Snapshots, ref)
	if len(r.Snapshots) < pageSize {
		return nil
	}
	key, err := s.putObject(ctx, historyObject{Ref: r.Ref, SnapshotIndex: r.Snapshots})
	if err != nil {
		return err
	}
	r.SnapshotPages = append(r.SnapshotPages, snapshotPage{Key: key, First: r.Snapshots[0].Through, Last: ref})
	r.Snapshots = nil
	return nil
}

func (s *Store) snapshotPage(ctx context.Context, ws protocol.WorkspaceID, pages []snapshotPage, i int) ([]snapshotRef, error) {
	p := pages[i]
	obj, err := s.object(ctx, ws, p.Key)
	if err != nil {
		return nil, err
	}
	refs := obj.SnapshotIndex
	var prev snapshotRef
	if i > 0 {
		prev = pages[i-1].Last
	}
	if len(refs) != pageSize || refs[0].Through != p.First || refs[pageSize-1] != p.Last || !validSnapshots(prev, refs) {
		return nil, protocol.ErrInvalid
	}
	return refs, nil
}

// Share full prefix pages. Only the one containing the cut may need reading.
func (s *Store) forkSnapshots(ctx context.Context, src, child *record, target history.Seq) error {
	pages := src.SnapshotPages
	i := sort.Search(len(pages), func(i int) bool { return pages[i].Last.Through >= target })
	child.SnapshotPages = pages[:i:i]
	refs := src.Snapshots
	if i < len(pages) {
		refs = nil
		if pages[i].First < target {
			var err error
			refs, err = s.snapshotPage(ctx, src.Ref.WorkspaceID, pages, i)
			if err != nil {
				return err
			}
		}
	}
	n := sort.Search(len(refs), func(i int) bool { return refs[i].Through >= target })
	child.Snapshots = refs[:n:n]
	boundary := child.latestSnapshot()
	if boundary.Key == "" {
		return nil
	}
	child.Checkpoint.SnapshotRef = &history.Selection{Key: boundary.Key, Through: boundary.Through}
	child.Checkpoint.ContextVersion = boundary.Version
	return s.resolveSnapshot(ctx, child)
}
