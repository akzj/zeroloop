package keyservice

import (
	"context"
	"errors"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

type OwnerOutputKind string

const (
	OutputNone     OwnerOutputKind = "none"
	OutputSnapshot OwnerOutputKind = "snapshot"
	OutputFinal    OwnerOutputKind = "final"
)

type OwnerOutput struct {
	Kind  OwnerOutputKind
	State centerprotocol.JobState
	Data  []byte
}

// ReadOwnerOutput resolves both the Job and its snapshot under the viewer's
// scope. A final object is eligible only after its result is committed.
func (s *Service) ReadOwnerOutput(ctx context.Context, user centerpolicy.Subject, requested Job) (OwnerOutput, error) {
	job, err := s.accessJob(ctx, requested.ID)
	if err != nil {
		return OwnerOutput{}, err
	}
	if job.Workspace != requested.Workspace || job.Agent != requested.Agent {
		return OwnerOutput{}, ErrDenied
	}
	if err := s.allowWorkspace(ctx, job.Workspace, "", user); err != nil {
		return OwnerOutput{}, err
	}
	scope := storeprotocol.JobScope{User: user, WorkspaceID: job.Workspace, AgentID: job.Agent, ExecutorID: job.Executor}
	view, err := s.store.ReadAgentJob(ctx, storeprotocol.JobReadRequest{ID: job.ID, Scope: scope})
	if errors.Is(err, storeprotocol.ErrNotFound) || errors.Is(err, storeprotocol.ErrInvalid) {
		return OwnerOutput{}, ErrDenied
	}
	if err != nil {
		return OwnerOutput{}, ErrUnavailable
	}
	if view.Job.Spec.ID != job.ID || !scope.Owns(view.Job) {
		return OwnerOutput{}, ErrDenied
	}
	output := OwnerOutput{Kind: OutputNone, State: view.Job.State}
	var finalErr error
	if view.Job.State == storeprotocol.Finished && view.Job.Result.LogsRef == job.ID+"-logs" {
		env, err := s.sealed(ctx, job.ID)
		if err == nil {
			plain, openErr := s.open(ctx, job, finalOutput, "", env)
			if openErr == nil {
				return OwnerOutput{Kind: OutputFinal, State: output.State, Data: plain}, nil
			}
			finalErr = ErrUnavailable
		} else if !errors.Is(err, ErrMissing) {
			finalErr = ErrUnavailable
		}
	}
	if view.Job.OutputBytes == 0 {
		return output, finalErr
	}
	if view.Output == nil || !readableEnvelope(*view.Output) || view.Job.OutputBytes > centerprotocol.MaxJobOutput ||
		len(view.Output.Ciphertext) > centerprotocol.MaxJobOutput+16 {
		return OwnerOutput{}, ErrUnavailable
	}
	plain, err := s.open(ctx, job, outputSnapshot, "", *view.Output)
	if err != nil || len(plain) != view.Job.OutputBytes {
		return OwnerOutput{}, ErrUnavailable
	}
	return OwnerOutput{Kind: OutputSnapshot, State: output.State, Data: plain}, nil
}
