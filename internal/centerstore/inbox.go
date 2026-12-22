package centerstore

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/jsonfile"
	"github.com/akzj/zeroloop/protocol"
)

type InboxDelivery struct {
	ChatRef
	protocol.Event `json:"event"`
}

func ChatDelivery(msg ChatMessage) InboxDelivery {
	event := protocol.Event{ID: "chat:" + msg.ID, Kind: protocol.UserMessage, OriginID: msg.ID}
	event.Payload, _ = json.Marshal(msg.Text)
	if msg.FromAgent != "" {
		event.Kind = protocol.ExternalEvent
		event.Payload, _ = json.Marshal(map[string]string{"type": "recv_from", "from": msg.FromAgent, "text": msg.Text})
	}
	return InboxDelivery{ChatRef: ChatRef{msg.WorkspaceID, msg.AgentID}, Event: event}
}

const MaxInboxBatch = 8

type InboxRequest struct {
	WorkerID       string `json:"worker_id"`
	AfterWorkspace string `json:"after_workspace,omitempty"`
}

type InboxReceipt struct {
	WorkerID    string `json:"worker_id"`
	WorkspaceID string `json:"workspace_id"`
	Through     uint64 `json:"through_seq"`
}

type InboxQueue interface {
	NextInbox(context.Context, InboxRequest) ([]InboxDelivery, error)
	AcknowledgeInbox(context.Context, InboxReceipt) (struct{}, error)
	ResolveAgentScope(context.Context, ChatOrigin) (JobScope, error)
	ResolveAgentOwner(context.Context, ChatRef, string) (centerpolicy.Subject, error)
	ResolveWorkspaceContext(context.Context, centerpolicy.Subject, string) (WorkspaceContextRoute, error)
}

func (ws *workspaceChat) appendInbox(event InboxDelivery) InboxDelivery {
	agent := ws.Agents[event.AgentID]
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

func (j *JSON) NextInbox(ctx context.Context, q InboxRequest) ([]InboxDelivery, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return nil, err
	}
	if j.state.Workers[q.WorkerID].State != WorkerActive {
		return nil, ErrFenced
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
		return ws.Inbox[:min(len(ws.Inbox), MaxInboxBatch)], nil
	}
	return nil, ErrNotFound
}

func (j *JSON) AcknowledgeInbox(ctx context.Context, q InboxReceipt) (struct{}, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return struct{}{}, err
	}
	ws, err := j.readWorkspace(q.WorkspaceID)
	if err != nil {
		return struct{}{}, err
	}
	if ws.WorkerID == "" || ws.WorkerID != q.WorkerID || j.state.Workers[q.WorkerID].State != WorkerActive {
		return struct{}{}, ErrFenced
	}
	if q.Through == 0 || q.Through > ws.ReceivedThrough+uint64(len(ws.Inbox)) {
		return struct{}{}, ErrInvalid
	}
	if q.Through <= ws.ReceivedThrough {
		return struct{}{}, nil
	}
	ws.Inbox = ws.Inbox[q.Through-ws.ReceivedThrough:]
	ws.ReceivedThrough = q.Through
	// NextInbox clears the ready marker after reconciling any new job notices.
	return struct{}{}, j.saveWorkspace(ws)
}

func (j *JSON) jobNoticeDir(workspace string) string {
	return filepath.Join(j.chatRoot(), "job-pending", workspace)
}

func hasJobCompletion(job Job) bool {
	return job.Spec.SourceEventID != "" && (job.State == Finished || job.State == Cancelled)
}

// The marker precedes publication of the terminal job. Reconciliation checks
// the job itself and records the job ID with both sequence numbers in one write.
func (j *JSON) prepareJobCompletion(job Job) error {
	if !hasJobCompletion(job) {
		return nil
	}
	workspace := job.Spec.Authorization.WorkspaceID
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
		if !hasJobCompletion(job) || job.Spec.Authorization.WorkspaceID != ws.ID || ws.JobEvents[id] {
			continue
		}
		agentID := job.Spec.Authorization.AgentID
		if _, err := ws.agent(agentID); err != nil {
			return err
		}
		payload, err := json.Marshal(struct {
			Type       string   `json:"type"`
			JobID      string   `json:"job_id"`
			ExecutorID string   `json:"executor_id"`
			State      JobState `json:"state"`
			ExitCode   *int     `json:"exit_code,omitempty"`
		}{"job_finished", id, job.Spec.ExecutorID, job.State, jobExitCode(job)})
		if err != nil {
			return err
		}
		ws.appendInbox(InboxDelivery{ChatRef: ChatRef{ws.ID, agentID}, Event: protocol.Event{
			ID: "job:" + id, Kind: protocol.ExternalEvent, OriginID: job.Spec.SourceEventID, Payload: payload,
		}})
		if ws.JobEvents == nil {
			ws.JobEvents = make(map[string]bool)
		}
		ws.JobEvents[id] = true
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

func jobExitCode(job Job) *int {
	if job.State == Finished {
		return &job.Result.ExitCode
	}
	return nil
}
