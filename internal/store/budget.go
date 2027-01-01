package store

import (
	"context"
	"time"

	sp "github.com/akzj/zeroloop/internal/storeprotocol"
)

type runKey struct {
	sp.ChatRef
	Started time.Time
}

func (j *JSON) activeJobs(ws string) int {
	n := 0
	for scope, ids := range j.unresolved {
		if scope.WorkspaceID == ws {
			for id := range ids {
				if job := j.state.Jobs[id]; activeJob(job) && !job.Spec.FileOperation {
					n++
				}
			}
		}
	}
	return n
}

func (j *JSON) Budget(ctx context.Context, q sp.BudgetQuery) (out sp.BudgetView, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err = j.check(ctx); err != nil {
		return
	}
	ws, err := j.readWorkspace(q.WorkspaceID)
	if err != nil {
		return out, err
	}
	if q.Worker != "" {
		if q.Set != nil || !j.workerOwnsWorkspace(ws, q.Worker) {
			return out, sp.ErrFenced
		}
	} else if !validSubject(q.Owner) || q.Owner != ws.Owner {
		return out, sp.ErrNotFound
	}
	var a agentChat
	if q.AgentID != "" {
		a, err = ws.agent(q.AgentID)
		if err != nil {
			return out, err
		}
	}
	if b := q.Set; b != nil {
		if q.AgentID != "" && a.Lifecycle != sp.ActiveAgent {
			return out, sp.ErrConflict
		}
		if b.DailyTokens < 0 || b.DailyTokens > 1<<52 || b.RunTokens < 0 || b.RunTokens > 1<<52 || b.RunSeconds < 0 || b.RunSeconds > 1<<32 || b.MaxAgents < 0 || b.MaxJobs < 0 ||
			(q.AgentID != "" && (b.MaxAgents != 0 || b.MaxJobs != 0)) || (q.AgentID == "" && (b.RunSeconds != 0 || b.RunTokens != 0)) {
			return out, sp.ErrInvalid
		}
		if q.AgentID == "" {
			ws.Budget = *b
		} else {
			a.Budget = *b
			ws.Agents[q.AgentID] = a
		}
		if err = j.saveWorkspace(ws); err != nil {
			return out, err
		}
	}
	out.Workspace, out.Agent = ws.Budget, a.Budget
	out.ActiveJobs = j.activeJobs(ws.ID)
	now := j.now().In(sp.UsageZone)
	today := sp.UsageDay(now)
	out.ResetAt = time.Date(now.Year(), now.Month(), now.Day()+1, 0, 0, 0, 0, sp.UsageZone)
	out.WorkspaceToday = j.daily[dayKey{sp.ChatRef{WorkspaceID: ws.ID}, today}]
	if q.AgentID != "" {
		out.AgentToday = j.daily[dayKey{q.ChatRef, today}]
	}
	out.Run = j.runs[runKey{q.ChatRef, q.RunStarted.UTC()}]
	return out, nil
}
