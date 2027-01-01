package jsonstore

import (
	"context"
	"fmt"
	"path/filepath"

	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/protocol"
)

type exchangeRecord struct {
	Ref      protocol.AgentRef        `json:"ref"`
	Exchange checkpoint.ModelExchange `json:"exchange"`
}

func (s *Store) exchangePath(ref protocol.AgentRef, slot int) string {
	return filepath.Join(s.workspace(ref.WorkspaceID), fmt.Sprintf("exchange-%s-%d.json", fileKey(string(ref.AgentID)), slot))
}

// Stage the new payload in the inactive slot. The agent file publishes the
// slot atomically with the model turn. An interrupted write can leave at
// most one unreferenced slot, reused by the next exchange.
func (s *Store) stageExchange(ctx context.Context, r *record) error {
	cp := &r.Checkpoint
	if cp.LastExchange != nil {
		slot := 1
		if r.ExchangeSlot == 1 {
			slot = 2
		}
		if err := s.write(ctx, string(r.Ref.WorkspaceID), s.exchangePath(r.Ref, slot), exchangeRecord{Ref: r.Ref, Exchange: *cp.LastExchange}); err != nil {
			return err
		}
		r.ExchangeSlot = slot
		cp.LastExchange = nil
	} else if cp.ClearExchange {
		r.ExchangeSlot = 0
	}
	cp.ClearExchange = false
	return nil
}

// LastExchange is an explicit diagnostic read. Recovery and scheduling never
// open the provider payload, even when it is missing or unreadable.
func (s *Store) LastExchange(ctx context.Context, ref protocol.AgentRef) (*checkpoint.ModelExchange, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.read(ctx, ref)
	if err != nil || r.ExchangeSlot == 0 {
		return nil, err
	}
	var data exchangeRecord
	if err := s.readFile(ctx, string(ref.WorkspaceID), s.exchangePath(ref, r.ExchangeSlot), &data); err != nil {
		return nil, err
	}
	if data.Ref != ref {
		return nil, protocol.ErrInvalid
	}
	return &data.Exchange, nil
}
