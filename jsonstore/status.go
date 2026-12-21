package jsonstore

import (
	"context"
	"os"

	"github.com/akzj/zeroloop/checkpoint"
	"github.com/akzj/zeroloop/mailbox"
	"github.com/akzj/zeroloop/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

var (
	_ checkpoint.StatusReader = (*Store)(nil)
	_ mailbox.PendingCounter  = (*Store)(nil)
)

// Keep only the metadata needed for polling, not the transcript or model
// exchanges. Durable writes and full record reads still use the JSON file.
type statusIndex struct {
	file   os.FileInfo
	agents map[protocol.AgentRef]agentStatus
}

type agentStatus struct {
	status   checkpoint.Status
	consumed protocol.EventSeq
	last     protocol.EventSeq
}

func buildStatusIndex(file os.FileInfo, data *database) statusIndex {
	index := statusIndex{file: file, agents: make(map[protocol.AgentRef]agentStatus)}
	for workspace, agents := range data.Workspaces {
		for id, record := range agents {
			if record == nil {
				continue
			}
			cp := record.Checkpoint
			ref := protocol.AgentRef{WorkspaceID: workspace, AgentID: id}
			index.agents[ref] = agentStatus{
				status: checkpoint.Status{
					State: cp.State, Revision: record.Revision, Failure: cp.Failure,
					ResumeRequested: cp.ResumeRequested,
					ContextFrom:     cp.ContextFrom, ContextUsage: cloneUsage(cp.ContextUsage),
				},
				consumed: cp.ConsumedThrough,
				last:     record.LastSequence,
			}
		}
	}
	return index
}

func (s *Store) readStatus(ctx context.Context, ref protocol.AgentRef) (agentStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return agentStatus{}, err
	}
	if s.path != "" {
		file, err := os.Stat(s.path)
		if err != nil {
			return agentStatus{}, err
		}
		old := s.status.file
		if old == nil || !os.SameFile(old, file) || old.Size() != file.Size() || !old.ModTime().Equal(file.ModTime()) {
			data, err := s.read()
			if err != nil {
				return agentStatus{}, err
			}
			s.status = buildStatusIndex(file, data)
		}
	}
	status, ok := s.status.agents[ref]
	if !ok {
		return agentStatus{}, protocol.ErrNotFound
	}
	return status, nil
}

func (s *Store) ReadCheckpointStatus(ctx context.Context, ref protocol.AgentRef) (checkpoint.Status, protocol.EventSeq, error) {
	meta, err := s.readStatus(ctx, ref)
	meta.status.ContextUsage = cloneUsage(meta.status.ContextUsage)
	return meta.status, meta.consumed, err
}

func (s *Store) PendingCount(ctx context.Context, ref protocol.AgentRef, after protocol.EventSeq) (int, error) {
	meta, err := s.readStatus(ctx, ref)
	if err != nil {
		return 0, err
	}
	// Mailbox rows that have already been consumed are removed on commit.
	first := max(after, meta.consumed)
	if meta.last <= first {
		return 0, nil
	}
	return int(meta.last - first), nil
}

func cloneUsage(usage *modelcontext.Usage) *modelcontext.Usage {
	if usage == nil {
		return nil
	}
	copy := *usage
	if usage.CachedTokens != nil {
		tokens := *usage.CachedTokens
		copy.CachedTokens = &tokens
	}
	if usage.ReasoningTokens != nil {
		tokens := *usage.ReasoningTokens
		copy.ReasoningTokens = &tokens
	}
	return &copy
}
