package store

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/akzj/zeroloop/internal/event"
	sp "github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/protocol"
)

// ChangeLifecycle closes business ingress in the same workspace transaction
// that records a durable stop request. A lost wakeup is repaired by NextInbox.
func (j *JSON) ChangeLifecycle(ctx context.Context, q sp.LifecycleRequest) (sp.Agent, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return sp.Agent{}, err
	}
	ws, err := j.readWorkspace(q.WorkspaceID)
	if err != nil {
		return sp.Agent{}, err
	}
	if !validSubject(q.Owner) || ws.Owner != q.Owner {
		return sp.Agent{}, sp.ErrNotFound
	}
	a, err := ws.agent(q.AgentID)
	if err != nil {
		return sp.Agent{}, err
	}
	// Only a confirmed Resume for this exact lifecycle can release jobs
	// that were queued before the archive. Previously dispatched jobs are
	// outside this set and can still publish their results.
	if q.ReleaseJobs {
		if q.Archive || q.Expected == nil || *q.Expected != a.LifecycleVersion || a.Lifecycle != sp.ActiveAgent {
			return sp.Agent{}, sp.ErrConflict
		}
		if len(a.HeldJobs) == 0 {
			return a.Agent, nil
		}
		held := a.HeldJobs
		a.HeldJobs = nil
		ws.Agents[a.ID] = a
		if err := j.saveWorkspace(ws); err != nil {
			return sp.Agent{}, err
		}
		for id := range held {
			if job := j.state.Jobs[id]; job.State == sp.Pending {
				j.emit(jobChange(job, event.JobAvailable))
			}
		}
		return a.Agent, nil
	}
	if q.Archive && (a.Lifecycle == sp.Archived || a.Lifecycle == sp.Archiving) || !q.Archive && (a.Lifecycle == sp.ActiveAgent || a.Lifecycle == sp.Restoring) {
		return a.Agent, nil
	}
	if q.Expected != nil && *q.Expected != a.LifecycleVersion || a.Lifecycle != sp.ActiveAgent && a.Lifecycle != sp.Archived {
		return sp.Agent{}, sp.ErrConflict
	}
	a.LifecycleVersion++
	if q.Archive {
		a.Lifecycle = sp.Archiving
		if a.InboxThrough > 0 {
			a.HeldJobs = nil
			scope := sp.JobScope{User: q.Owner, WorkspaceID: ws.ID, AgentID: a.ID}
			for id := range j.unresolved[scope] {
				if job := j.state.Jobs[id]; job.State == sp.Pending && scope.Owns(job) {
					if a.HeldJobs == nil {
						a.HeldJobs = make(map[string]bool)
					}
					a.HeldJobs[id] = true
				}
			}
		}
	} else {
		a.Lifecycle = sp.Restoring
	}
	if a.InboxThrough == 0 {
		j.completeLifecycle(&a)
	} else if err = j.markWorkspacePending(ws.ID); err != nil {
		return sp.Agent{}, err
	}
	ws.Agents[a.ID] = a
	if err = j.saveAgentChange(ws, event.ChatReceiptUpdated, a.ID); err != nil {
		return sp.Agent{}, err
	}
	if a.InboxThrough != 0 {
		j.emit(inboxAvailable(ws.ID, ws.WorkerID))
	}
	return a.Agent, nil
}

func (j *JSON) completeLifecycle(a *agentChat) {
	if a.Lifecycle == sp.Archiving {
		now := j.now().UTC()
		a.ArchivedAt = &now
		a.Lifecycle = sp.Archived
	} else {
		a.ArchivedAt = nil
		a.Lifecycle = sp.ActiveAgent
	}
}

func (ws workspaceChat) lifecycleCommand() (sp.InboxDelivery, bool) {
	for _, a := range ws.Agents {
		action := "archive"
		switch a.Lifecycle {
		case sp.Archiving:
		case sp.Restoring:
			action = "unarchive"
		default:
			continue
		}
		return sp.InboxDelivery{Lifecycle: action, Branch: a.Branch, ChatRef: sp.ChatRef{WorkspaceID: ws.ID, AgentID: a.ID}, Event: protocol.Event{WorkspaceSeq: a.LifecycleVersion}}, true
	}
	return sp.InboxDelivery{}, false
}

func (j *JSON) confirmLifecycle(ws workspaceChat, q sp.InboxReceipt) error {
	a, err := ws.agent(q.LifecycleAgent)
	if err != nil {
		return err
	}
	if q.Through == 0 || a.LifecycleVersion != q.Through {
		return sp.ErrConflict
	}
	if a.Lifecycle != sp.Archiving && a.Lifecycle != sp.Restoring {
		return nil
	}
	j.completeLifecycle(&a)
	ws.Agents[a.ID] = a
	return j.saveAgentChange(ws, event.ChatReceiptUpdated, a.ID)
}

// ArchivedAgents scans each workspace once. Only the requested metadata page
// crosses the Store RPC boundary. Pending archives sort ahead of completed ones.
func (j *JSON) ArchivedAgents(ctx context.Context, q sp.ArchiveQuery) (sp.ArchivePage, error) {
	if q.Offset < 0 || q.Limit < 1 || q.Limit > 64 {
		return sp.ArchivePage{}, sp.ErrInvalid
	}
	search := strings.ToLower(strings.TrimSpace(q.Search))
	items := []sp.Agent{}
	err := j.walkWorkspaces(ctx, q.Owner, func(ws workspaceChat) {
		if q.Workspace != "" && q.Workspace != ws.ID {
			return
		}
		for _, a := range ws.Agents {
			if a.Lifecycle != sp.ActiveAgent && (search == "" || strings.Contains(strings.ToLower(a.Name+" "+a.ID+" "+ws.ID), search)) {
				items = append(items, a.Agent)
			}
		}
	})
	if err != nil {
		return sp.ArchivePage{}, err
	}
	slices.SortFunc(items, func(a, b sp.Agent) int {
		if a.ArchivedAt == nil && b.ArchivedAt != nil {
			return -1
		}
		if b.ArchivedAt == nil && a.ArchivedAt != nil {
			return 1
		}
		if a.ArchivedAt != nil {
			if c := b.ArchivedAt.Compare(*a.ArchivedAt); c != 0 {
				return c
			}
		}
		return cmp.Or(cmp.Compare(a.WorkspaceID, b.WorkspaceID), cmp.Compare(a.ID, b.ID))
	})
	start := min(q.Offset, len(items))
	return sp.ArchivePage{Items: items[start:min(start+q.Limit, len(items))], Total: len(items)}, nil
}
