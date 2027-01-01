package jsonstore

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"

	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/protocol"
)

type modelRef struct {
	Slot     int               `json:"slot"`
	Revision protocol.Revision `json:"revision"`
}
type modelRecord struct {
	Ref      protocol.AgentRef `json:"ref"`
	Revision protocol.Revision `json:"revision"`
	Version  uint64            `json:"context_version"`
	State    json.RawMessage   `json:"state"`
}

func (s *Store) modelPath(ref protocol.AgentRef, slot int) string {
	return filepath.Join(s.workspace(ref.WorkspaceID), fmt.Sprintf("model-%s-%d.json", fileKey(string(ref.AgentID)), slot))
}

// Unlike the diagnostic exchange, continuation state is required for replay.
// Publish the inactive slot and its generation with the matching checkpoint.
func (s *Store) stageModel(ctx context.Context, r *record) error {
	cp := &r.Checkpoint
	if cp.PreserveModelState {
		if len(cp.ModelState) != 0 {
			return protocol.ErrInvalid
		}
		return nil
	}
	if len(cp.ModelState) == 0 {
		r.Model = nil
		return nil
	}
	slot := 1
	if r.Model != nil && r.Model.Slot == 1 {
		slot = 2
	}
	data := modelRecord{Ref: r.Ref, Revision: r.Revision, Version: cp.ContextVersion, State: cp.ModelState}
	if err := s.write(ctx, string(r.Ref.WorkspaceID), s.modelPath(r.Ref, slot), data); err != nil {
		return err
	}
	r.Model = &modelRef{Slot: slot, Revision: r.Revision}
	cp.ModelState = nil
	return nil
}

// Hold the store lock across reading the pointer and its file; a concurrent
// commit may otherwise recycle a slot between reads.
func (s *Store) Load(ctx context.Context, ref protocol.AgentRef) (checkpoint.AgentRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return checkpoint.AgentRecord{}, err
	}
	r, err := s.read(ctx, ref)
	if err != nil {
		return checkpoint.AgentRecord{}, err
	}
	if err = s.resolveSnapshot(ctx, r); err != nil {
		return checkpoint.AgentRecord{}, err
	}
	if r.Model != nil {
		var data modelRecord
		if err = s.readFile(ctx, string(ref.WorkspaceID), s.modelPath(ref, r.Model.Slot), &data); err != nil {
			return checkpoint.AgentRecord{}, fmt.Errorf("read model continuation: %w", err)
		}
		if data.Ref != ref || data.Revision != r.Model.Revision || data.Version != r.Checkpoint.ContextVersion || len(data.State) == 0 {
			return checkpoint.AgentRecord{}, protocol.ErrInvalid
		}
		r.Checkpoint.ModelState = data.State
	}
	return r.AgentRecord, nil
}

func (s *Store) LoadRuntime(ctx context.Context, ref protocol.AgentRef) (checkpoint.AgentRecord, error) {
	r, err := s.load(ctx, ref)
	if err != nil {
		return checkpoint.AgentRecord{}, err
	}
	r.Checkpoint.PreserveModelState = true
	return r.AgentRecord, nil
}
