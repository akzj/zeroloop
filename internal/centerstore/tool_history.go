package centerstore

import (
	"context"
	"slices"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
)

type ToolCallState string

const (
	ToolRunning   ToolCallState = "running"
	ToolCompleted ToolCallState = "completed"
	ToolFailed    ToolCallState = "failed"

	toolHistoryLimit = 100
)

type ToolCall struct {
	ID          string        `json:"id"`
	Name        string        `json:"name"`
	Intent      string        `json:"intent,omitempty"`
	State       ToolCallState `json:"state"`
	At          time.Time     `json:"at"`
	FinishedAt  time.Time     `json:"finished_at,omitzero"`
	ExecutorID  string        `json:"executor_id,omitempty"`
	JobID       string        `json:"job_id,omitempty"`
	Recipient   string        `json:"recipient,omitempty"`
	JobState    JobState      `json:"job_state,omitempty"`
	JobExitCode *int          `json:"job_exit_code,omitempty"`
}

type ToolCallUpdate struct {
	ID         string        `json:"id"`
	Name       string        `json:"name"`
	Intent     string        `json:"intent,omitempty"`
	State      ToolCallState `json:"state"`
	ExecutorID string        `json:"executor_id,omitempty"`
	JobID      string        `json:"job_id,omitempty"`
	Recipient  string        `json:"recipient,omitempty"`
}

type ToolHistory interface {
	RecordToolCall(context.Context, ChatOrigin, ToolCallUpdate) (struct{}, error)
	ListToolCalls(context.Context, centerpolicy.Subject, ChatRef) ([]ToolCall, error)
}

func (j *JSON) RecordToolCall(ctx context.Context, origin ChatOrigin, q ToolCallUpdate) (struct{}, error) {
	if !validID.MatchString(q.ID) || !validID.MatchString(q.Name) ||
		(q.State != ToolRunning && q.State != ToolCompleted && q.State != ToolFailed) ||
		(q.ExecutorID != "" && !validID.MatchString(q.ExecutorID)) ||
		(q.JobID != "" && !validID.MatchString(q.JobID)) ||
		(q.Recipient != "" && !validID.MatchString(q.Recipient)) {
		return struct{}{}, ErrInvalid
	}
	if q.Intent != "" {
		intent, err := centerprotocol.NormalizeExecIntent(q.Intent)
		if err != nil || q.Name != centerprotocol.ToolExecCommand {
			return struct{}{}, ErrInvalid
		}
		q.Intent = intent
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return struct{}{}, err
	}
	ws, err := j.readWorkspace(origin.WorkspaceID)
	if err != nil {
		return struct{}{}, err
	}
	agent, err := ws.agent(origin.AgentID)
	if err != nil {
		return struct{}{}, err
	}
	if _, err := j.agentScope(ws, agent, origin); err != nil {
		return struct{}{}, err
	}
	now := j.now().UTC()
	i := slices.IndexFunc(agent.ToolCalls, func(call ToolCall) bool { return call.ID == q.ID })
	if i < 0 {
		agent.ToolCalls = append(agent.ToolCalls, ToolCall{
			ID: q.ID, Name: q.Name, Intent: q.Intent, State: q.State, At: now,
			ExecutorID: q.ExecutorID, JobID: q.JobID, Recipient: q.Recipient,
		})
		i = len(agent.ToolCalls) - 1
	} else {
		if agent.ToolCalls[i].Name != q.Name {
			return struct{}{}, ErrConflict
		}
		if agent.ToolCalls[i].State != ToolRunning || q.State == ToolRunning {
			return struct{}{}, nil
		}
	}
	if q.State != ToolRunning {
		call := &agent.ToolCalls[i]
		call.State, call.FinishedAt, call.JobID = q.State, now, q.JobID
		if call.Intent == "" {
			call.Intent = q.Intent
		}
	}
	agent.ToolCalls = agent.ToolCalls[max(0, len(agent.ToolCalls)-toolHistoryLimit):]
	ws.Agents[agent.ID] = agent
	return struct{}{}, j.saveWorkspace(ws)
}

func (j *JSON) ListToolCalls(ctx context.Context, owner centerpolicy.Subject, ref ChatRef) ([]ToolCall, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	ws, err := j.readWorkspace(ref.WorkspaceID)
	if err != nil {
		return nil, err
	}
	if ws.Owner != owner {
		return nil, ErrNotFound
	}
	agent, err := ws.agent(ref.AgentID)
	if err != nil {
		return nil, err
	}
	calls := make([]ToolCall, len(agent.ToolCalls))
	scope := JobScope{User: owner, WorkspaceID: ref.WorkspaceID, AgentID: ref.AgentID}
	for i, call := range agent.ToolCalls {
		if job, ok := j.state.Jobs[call.JobID]; ok && scope.Owns(job) {
			call.JobState, call.JobExitCode = job.State, jobExitCode(job)
		}
		calls[len(calls)-1-i] = call
	}
	return calls, nil
}
