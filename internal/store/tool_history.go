package store

import (
	"context"
	"slices"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/event"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

const toolHistoryLimit = 100

func (j *JSON) RecordToolCall(ctx context.Context, origin storeprotocol.ChatOrigin, q storeprotocol.ToolCallUpdate) (struct{}, error) {
	if !validID.MatchString(q.ID) || !validID.MatchString(q.Name) ||
		(q.State != storeprotocol.ToolRunning && q.State != storeprotocol.ToolCompleted && q.State != storeprotocol.ToolFailed) ||
		(q.ExecutorID != "" && !validID.MatchString(q.ExecutorID)) ||
		(q.JobID != "" && !validID.MatchString(q.JobID)) ||
		(q.Recipient != "" && !validID.MatchString(q.Recipient)) {
		return struct{}{}, storeprotocol.ErrInvalid
	}
	if q.Intent != "" {
		intent, err := centerprotocol.NormalizeExecIntent(q.Intent)
		if err != nil {
			return struct{}{}, storeprotocol.ErrInvalid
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
	i := slices.IndexFunc(agent.ToolCalls, func(call storeprotocol.ToolCall) bool { return call.ID == q.ID })
	if i < 0 {
		if agent.Lifecycle != storeprotocol.ActiveAgent && q.State == storeprotocol.ToolRunning {
			return struct{}{}, storeprotocol.ErrFenced
		}
		agent.ToolCalls = append(agent.ToolCalls, storeprotocol.ToolCall{
			ID: q.ID, Trace: q.Trace, Name: q.Name, Intent: q.Intent, State: q.State, At: now,
			ExecutorID: q.ExecutorID, JobID: q.JobID, Recipient: q.Recipient,
		})
		i = len(agent.ToolCalls) - 1
	} else {
		if agent.ToolCalls[i].Name != q.Name {
			return struct{}{}, storeprotocol.ErrConflict
		}
		if agent.ToolCalls[i].State != storeprotocol.ToolRunning || q.State == storeprotocol.ToolRunning {
			return struct{}{}, nil
		}
	}
	if q.State != storeprotocol.ToolRunning {
		call := &agent.ToolCalls[i]
		call.State, call.FinishedAt = q.State, now
		if q.Trace != (centerprotocol.ToolTrace{}) {
			call.Trace = q.Trace
		}
		if q.JobID != "" {
			call.JobID = q.JobID
		}
		if call.Intent == "" {
			call.Intent = q.Intent
		}
	}
	agent.ToolCalls = agent.ToolCalls[max(0, len(agent.ToolCalls)-toolHistoryLimit):]
	ws.Agents[agent.ID] = agent
	return struct{}{}, j.saveAgentChange(ws, event.ToolCallUpdated, agent.ID)
}

func (j *JSON) ListToolCalls(ctx context.Context, owner centerpolicy.Subject, ref storeprotocol.ChatRef) ([]storeprotocol.ToolCall, error) {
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
		return nil, storeprotocol.ErrNotFound
	}
	agent, err := ws.agent(ref.AgentID)
	if err != nil {
		return nil, err
	}
	return j.toolCalls(ws, agent), nil
}

// toolCalls is also the projection used by the WebUI event stream.
func (j *JSON) toolCalls(ws workspaceChat, agent agentChat) []storeprotocol.ToolCall {
	calls := make([]storeprotocol.ToolCall, len(agent.ToolCalls))
	scope := storeprotocol.JobScope{User: ws.Owner, WorkspaceID: ws.ID, AgentID: agent.ID}
	for i, call := range agent.ToolCalls {
		if job, ok := j.state.Jobs[call.JobID]; ok && scope.Owns(job) {
			if centerprotocol.IsJobTool(call.Name) {
				call.JobTrace = job.Trace
			}
			call.JobState, call.JobExitCode = job.State, jobExitCode(job)
			call.JobCancelRequested, call.JobCancelled = job.CancelRequested, job.Result.Cancelled
			call.JobTimedOut = job.Result.TimedOut
			call.JobOutputBytes = job.OutputBytes
		} else {
			call.JobID = ""
		}
		calls[len(calls)-1-i] = call
	}
	return calls
}
