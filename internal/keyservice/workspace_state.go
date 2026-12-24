package keyservice

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
)

// ValidWorkspaceStateKey requires a Transit key dedicated to Worker state.
func ValidWorkspaceStateKey(key, jobKey string) bool {
	return identifier.MatchString(key) && key != jobKey
}

func (s *Service) workspaceStateContext(ctx context.Context, worker, workspace string) ([32]byte, error) {
	binding := sha256.Sum256([]byte("zeroloop-workspace-state-v1:" + workspace))
	if !ValidWorkspaceStateKey(s.WorkspaceStateKey, s.key) || s.vault == nil || s.WorkspaceRegistry == nil {
		return binding, ErrUnavailable
	}
	if !taskID.MatchString(workspace) || !centeridentity.ValidNodeID(worker) {
		return binding, ErrDenied
	}
	node := centeridentity.Node{Role: centeridentity.Worker, ID: worker}
	current, err := s.WorkspaceRegistry.Binding(ctx, node)
	if err != nil {
		return binding, ErrUnavailable
	}
	if !current.Enabled || current.Node != node {
		return binding, ErrDenied
	}
	return binding, s.allowWorkspace(ctx, workspace, worker, centerpolicy.Subject{})
}

func (s *Service) createWorkspaceStateKey(ctx context.Context, worker, workspace string) ([]byte, []byte, error) {
	binding, err := s.workspaceStateContext(ctx, worker, workspace)
	if err != nil {
		return nil, nil, err
	}
	// Bind the payload as well as the Transit context so identity remains
	// authenticated even if the Transit key was provisioned without derivation.
	var payload [64]byte
	defer clear(payload[:])
	copy(payload[:32], binding[:])
	rand.Read(payload[32:])
	wrapped, err := s.vault.Wrap(ctx, s.WorkspaceStateKey, binding[:], payload[:])
	if err != nil {
		return nil, nil, err
	}
	return append([]byte(nil), payload[32:]...), wrapped, nil
}

func (s *Service) openWorkspaceStateKey(ctx context.Context, worker, workspace string, wrapped []byte) ([]byte, error) {
	binding, err := s.workspaceStateContext(ctx, worker, workspace)
	if err != nil {
		return nil, err
	}
	if len(wrapped) == 0 || len(wrapped) > 8192 {
		return nil, ErrDenied
	}
	payload, err := s.vault.Unwrap(ctx, s.WorkspaceStateKey, binding[:], wrapped)
	if err != nil {
		return nil, err
	}
	defer clear(payload)
	if len(payload) != 64 || subtle.ConstantTimeCompare(payload[:32], binding[:]) != 1 {
		return nil, ErrDenied
	}
	return append([]byte(nil), payload[32:]...), nil
}
