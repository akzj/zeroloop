package store

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/akzj/zeroloop/internal/event"
	"github.com/akzj/zeroloop/internal/jsonfile"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/protocol"
)

func inboxAvailable(ws, worker string) event.Event {
	return event.Event{Type: event.InboxAvailable, WorkspaceID: ws, WorkerID: worker}
}

func (ws *workspaceChat) appendInbox(event storeprotocol.InboxDelivery) storeprotocol.InboxDelivery {
	agent := ws.Agents[event.AgentID]
	if agent.InboxThrough == 0 {
		event.Branch = agent.Branch
	}
	agent.InboxThrough++
	ws.Agents[event.AgentID] = agent
	event.WorkspaceSeq = ws.ReceivedThrough + uint64(len(ws.Inbox)) + 1
	event.AgentSeq = agent.InboxThrough
	ws.Inbox = append(ws.Inbox, event)
	return event
}

func (j *JSON) markWorkspacePending(id string) error {
	return jsonfile.Write(j.pendingPath(id), id)
}

func (j *JSON) NextInbox(ctx context.Context, q storeprotocol.InboxRequest) ([]storeprotocol.InboxDelivery, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	if j.state.Workers[q.WorkerID].State != storeprotocol.WorkerActive {
		return nil, storeprotocol.ErrFenced
	}
	entries, err := os.ReadDir(j.pendingDir())
	if err != nil {
		return nil, err
	}
	// Rotate batches across Workspaces served by this connection.
	start := 0
	if q.AfterWorkspace != "" {
		for start < len(entries) && entries[start].Name() <= q.AfterWorkspace+".json" {
			start++
		}
	}
	for i := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entry := entries[(start+i)%len(entries)]
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !validID.MatchString(id) {
			continue
		}
		ws, err := j.readWorkspace(id)
		if err != nil {
			return nil, err
		}
		if ws.WorkerID != "" && ws.WorkerID != q.WorkerID {
			continue
		}
		if cmd, ok := ws.lifecycleCommand(); ok {
			if ws.WorkerID == "" {
				ws.WorkerID = q.WorkerID
				if err := j.saveWorkspace(ws); err != nil {
					return nil, err
				}
			}
			return []storeprotocol.InboxDelivery{cmd}, nil
		}
		if err := j.enqueueJobNotices(ctx, &ws); err != nil {
			return nil, err
		}
		if len(ws.Inbox) == 0 {
			if err := os.Remove(j.pendingPath(id)); err != nil {
				return nil, err
			}
			continue
		}
		if ws.WorkerID == "" {
			ws.WorkerID = q.WorkerID
			if err := j.saveWorkspace(ws); err != nil {
				return nil, err
			}
		}
		return ws.Inbox[:min(len(ws.Inbox), storeprotocol.MaxInboxBatch)], nil
	}
	return nil, storeprotocol.ErrNotFound
}

func (j *JSON) AcknowledgeInbox(ctx context.Context, q storeprotocol.InboxReceipt) (struct{}, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return struct{}{}, err
	}
	ws, err := j.readWorkspace(q.WorkspaceID)
	if err != nil {
		return struct{}{}, err
	}
	if ws.WorkerID == "" || ws.WorkerID != q.WorkerID || j.state.Workers[q.WorkerID].State != storeprotocol.WorkerActive {
		return struct{}{}, storeprotocol.ErrFenced
	}
	if q.LifecycleAgent != "" {
		return struct{}{}, j.confirmLifecycle(ws, q)
	}
	if q.Through == 0 || q.Through > ws.ReceivedThrough+uint64(len(ws.Inbox)) {
		return struct{}{}, storeprotocol.ErrInvalid
	}
	if q.Through <= ws.ReceivedThrough {
		return struct{}{}, nil
	}
	ws.Inbox = ws.Inbox[q.Through-ws.ReceivedThrough:]
	ws.ReceivedThrough = q.Through
	// NextInbox clears the ready marker after reconciling any new job notices.
	return struct{}{}, j.saveAgentChange(ws, event.ChatReceiptUpdated, "")
}

func (j *JSON) jobNoticeDir(workspace string) string {
	return filepath.Join(j.chatRoot(), "job-pending", workspace)
}

func hasJobNotice(job storeprotocol.Job) bool {
	return job.Spec.SourceEventID != "" && (job.State == storeprotocol.ResultUnknown || job.State == storeprotocol.Finished || job.State == storeprotocol.Cancelled)
}

func (j *JSON) prepareJobNotice(job storeprotocol.Job) error {
	workspace := job.Spec.Authorization.WorkspaceID
	// A late result may arrive before the Worker reads the uncertainty notice.
	// Materialize the committed notice before replacing its source state.
	if j.state.Jobs[job.Spec.ID].State == storeprotocol.ResultUnknown {
		ws, err := j.readWorkspace(workspace)
		if err != nil {
			return err
		}
		if err = j.enqueueJobNotices(context.Background(), &ws); err != nil {
			return err
		}
	}
	if err := j.markWorkspacePending(workspace); err != nil {
		return err
	}
	return jsonfile.Write(filepath.Join(j.jobNoticeDir(workspace), job.Spec.ID+".json"), job.Spec.ID)
}

func (j *JSON) enqueueJobNotices(ctx context.Context, ws *workspaceChat) error {
	dir := j.jobNoticeDir(ws.ID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	changed := false
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		id, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok || !validID.MatchString(id) {
			continue
		}
		job := j.state.Jobs[id]
		kind, prefix, seen := "job_finished", "job:", &ws.JobEvents
		if job.State == storeprotocol.ResultUnknown {
			kind, prefix, seen = "job_result_unknown", "job_unknown:", &ws.UnknownJobEvents
		}
		if !hasJobNotice(job) || job.Spec.Authorization.WorkspaceID != ws.ID || (*seen)[id] {
			continue
		}
		agentID := job.Spec.Authorization.AgentID
		if _, err := ws.agent(agentID); err != nil {
			return err
		}
		state := job.State
		if job.Result.Cancelled {
			state = storeprotocol.Cancelled
		}
		payload, err := json.Marshal(struct {
			Type       string                 `json:"type"`
			JobID      string                 `json:"job_id"`
			ExecutorID string                 `json:"executor_id"`
			State      storeprotocol.JobState `json:"state"`
			ExitCode   *int                   `json:"exit_code,omitempty"`
		}{kind, id, job.Spec.ExecutorID, state, jobExitCode(job)})
		if err != nil {
			return err
		}
		ws.appendInbox(storeprotocol.InboxDelivery{ChatRef: storeprotocol.ChatRef{WorkspaceID: ws.ID, AgentID: agentID}, Event: protocol.Event{
			ID: prefix + id, Kind: protocol.ExternalEvent, OriginID: job.Spec.SourceEventID, Payload: payload,
		}})
		if *seen == nil {
			*seen = make(map[string]bool)
		}
		(*seen)[id] = true
		changed = true
	}
	if changed {
		if err := j.saveWorkspace(*ws); err != nil {
			return err
		}
	}
	for _, entry := range entries {
		if id, ok := strings.CutSuffix(entry.Name(), ".json"); ok && validID.MatchString(id) {
			if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func jobExitCode(job storeprotocol.Job) *int {
	if job.State == storeprotocol.Finished {
		return &job.Result.ExitCode
	}
	return nil
}
