package jsonstore

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/akzj/zeroloop/protocol"
)

// IDs are hashed into separate namespaces. A leaf holds at most 64 receipts.
// Each edge selects one of two files for its prefix. Only the mutable Agent
// record publishes the new root; the other slots are reusable after a crash.
// Pages belong to one agent, never to its forks. Access requires Store.mu.
const receiptLimit = 64

type receiptRoot [16]uint8

type receiptPage struct {
	Ref      protocol.AgentRef  `json:"ref"`
	Prefix   string             `json:"prefix"`
	Slot     uint8              `json:"slot"`
	Children *receiptRoot       `json:"children,omitempty"`
	Items    map[string]receipt `json:"items,omitempty"`
}

func eventKey(id string) string { return fileKey("event:" + id) }
func callKey(id string) string  { return fileKey("call:" + id) }

func (s *Store) receiptPath(ref protocol.AgentRef, prefix string, slot uint8) string {
	return filepath.Join(s.workspace(ref.WorkspaceID), fmt.Sprintf("receipts-%s-%s-%d.json", fileKey(string(ref.AgentID)), prefix, slot))
}

func (p *receiptPage) valid() bool {
	if p.Slot < 1 || p.Slot > 2 || len(p.Prefix) < 1 || len(p.Prefix) > 64 || strings.Trim(p.Prefix, "0123456789abcdef") != "" {
		return false
	}
	if p.Children != nil {
		if len(p.Items) != 0 || len(p.Prefix) == 64 || *p.Children == (receiptRoot{}) {
			return false
		}
		for _, child := range p.Children {
			if child > 2 {
				return false
			}
		}
		return true
	}
	if len(p.Items) == 0 || len(p.Items) > receiptLimit {
		return false
	}
	for key, item := range p.Items {
		if len(key) != 64 || !strings.HasPrefix(key, p.Prefix) || strings.Trim(key, "0123456789abcdef") != "" || item.Sequence == 0 || item.Fingerprint == "" {
			return false
		}
	}
	return true
}

func (s *Store) loadReceipts(ctx context.Context, ref protocol.AgentRef, prefix string, slot uint8) (receiptPage, error) {
	var p receiptPage
	if err := s.readFile(ctx, string(ref.WorkspaceID), s.receiptPath(ref, prefix, slot), &p); err != nil {
		return p, err
	}
	if p.Ref != ref || p.Prefix != prefix || p.Slot != slot || !p.valid() {
		return p, protocol.ErrInvalid
	}
	return p, nil
}

func (s *Store) lookupReceipt(ctx context.Context, r *record, key string) (receipt, bool, error) {
	root := &r.Receipts
	for i := 0; i < len(key); i++ {
		slot := root[strings.IndexByte("0123456789abcdef", key[i])]
		if slot == 0 {
			return receipt{}, false, nil
		}
		p, err := s.loadReceipts(ctx, r.Ref, key[:i+1], slot)
		if err != nil {
			return receipt{}, false, err
		}
		if p.Children == nil {
			item, ok := p.Items[key]
			return item, ok, nil
		}
		root = p.Children
	}
	return receipt{}, false, protocol.ErrInvalid
}

// Batch all changes for a prefix together so two IDs in the same append
// cannot rotate a slot twice and overwrite a still-published page.
func (s *Store) stageReceipts(ctx context.Context, ref protocol.AgentRef, root *receiptRoot, depth int, items map[string]receipt) error {
	if depth >= 64 {
		return protocol.ErrInvalid
	}
	var groups [16]map[string]receipt
	var prefixes [16]string
	for key, item := range items {
		i := strings.IndexByte("0123456789abcdef", key[depth])
		if groups[i] == nil {
			groups[i] = make(map[string]receipt)
			prefixes[i] = key[:depth+1]
		}
		groups[i][key] = item
	}
	for i, group := range groups {
		if len(group) == 0 {
			continue
		}
		prefix := prefixes[i]
		p := receiptPage{Ref: ref, Prefix: prefix}
		if root[i] != 0 {
			old, err := s.loadReceipts(ctx, ref, prefix, root[i])
			if err != nil {
				return err
			}
			p = old
		}
		for key, item := range p.Items {
			if _, ok := group[key]; ok {
				return protocol.ErrConflict
			}
			group[key] = item
		}
		if p.Children != nil || len(group) > receiptLimit {
			if p.Children == nil {
				p.Children = new(receiptRoot)
			}
			p.Items = nil
			if err := s.stageReceipts(ctx, ref, p.Children, depth+1, group); err != nil {
				return err
			}
		} else {
			p.Items = group
		}
		p.Slot = 1
		if root[i] == 1 {
			p.Slot = 2
		}
		if err := s.write(ctx, string(ref.WorkspaceID), s.receiptPath(ref, prefix, p.Slot), p); err != nil {
			return err
		}
		root[i] = p.Slot
	}
	return nil
}
