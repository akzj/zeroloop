package jsonstore

import (
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"

	"github.com/akzj/zeroloop/internal/jsonfile"
	"github.com/akzj/zeroloop/internal/workeragent/intent"
	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/protocol"
)

// ApplyIntent is only called while draining this agent's delivery queue.
// Save the resulting state and the tool receipt in one encrypted record.
// A crash before the separate delivery ACK can only replay that receipt.
func (s *Store) ApplyIntent(ctx context.Context, ref protocol.AgentRef, d checkpoint.Delivery) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, err
	}
	r, err := s.read(ctx, ref)
	if err != nil {
		return false, err
	}
	cp := r.Checkpoint
	if cp.State != checkpoint.Running || len(cp.Deliveries) == 0 || !reflect.DeepEqual(cp.Deliveries[0], d) || d.Message.Kind != protocol.ToolCall || !intent.IsTool(d.Message.ToolName) {
		return false, protocol.ErrConflict
	}
	event := protocol.Event{ID: d.ID + ":result", Kind: protocol.ToolResult, CallID: d.Message.CallID}
	if _, ok, err := s.lookupReceipt(ctx, r, eventKey(event.ID)); err != nil {
		return false, err
	} else if ok {
		for _, pending := range r.Pending {
			if pending.ID == event.ID {
				var result struct {
					Error string `json:"error"`
				}
				if err := json.Unmarshal(pending.Payload, &result); err != nil {
					return false, err
				}
				return result.Error == "", jsonfile.SyncDir(filepath.Dir(s.agentPath(ref)))
			}
		}
		return false, protocol.ErrConflict
	}
	next, view, invalid := r.Intents.Apply(d.Message.ToolName, d.ID, d.Message.Payload)
	if invalid != nil {
		event.Payload, err = json.Marshal(map[string]string{"error": invalid.Error()})
	} else {
		r.Intents = next
		event.Payload, err = json.Marshal(view)
	}
	if err != nil {
		return false, err
	}
	fingerprint, err := eventFingerprint(event)
	if err != nil {
		return false, err
	}
	_, err = s.appendLocked(ctx, r, event, fingerprint)
	return invalid == nil, err
}

func (s *Store) IntentSnapshot(ctx context.Context, ref protocol.AgentRef) (string, error) {
	r, err := s.load(ctx, ref)
	if err != nil {
		return "", err
	}
	return r.Intents.Snapshot(), nil
}
