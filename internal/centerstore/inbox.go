package centerstore

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/akzj/zeroloop/internal/jsonfile"
	"github.com/akzj/zeroloop/protocol"
)

type InboxDelivery struct {
	ChatRef
	Event protocol.Event `json:"event"`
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

type InboxQueue interface {
	NextInbox(context.Context, string) (InboxDelivery, error)
	AcknowledgeInbox(context.Context, ChatReceipt) (struct{}, error)
	ResolveAgentScope(context.Context, ChatOrigin) (JobScope, error)
}

func (j *JSON) NextInbox(ctx context.Context, workerID string) (InboxDelivery, error) {
	notice, err := j.nextJobCompletion(ctx, workerID)
	if !errors.Is(err, ErrNotFound) {
		return notice, err
	}
	msg, err := j.NextChatMessage(ctx, workerID)
	if err != nil {
		return InboxDelivery{}, err
	}
	return ChatDelivery(msg), nil
}

func (j *JSON) AcknowledgeInbox(ctx context.Context, q ChatReceipt) (struct{}, error) {
	if id, ok := strings.CutPrefix(q.MessageID, "chat:"); ok {
		q.MessageID = id
		return j.AcknowledgeChatMessage(ctx, q)
	}
	if id, ok := strings.CutPrefix(q.MessageID, "job:"); ok {
		q.MessageID = id
		return struct{}{}, j.acknowledgeJobCompletion(ctx, q)
	}
	return struct{}{}, ErrInvalid
}

func (j *JSON) jobNoticeDir() string       { return filepath.Join(j.chatRoot(), "job-pending") }
func (j *JSON) jobNotice(id string) string { return filepath.Join(j.jobNoticeDir(), id+".json") }

func hasJobCompletion(job Job) bool {
	return job.Spec.SourceEventID != "" && (job.State == Finished || job.State == Cancelled)
}

func (j *JSON) nextJobCompletion(ctx context.Context, workerID string) (InboxDelivery, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return InboxDelivery{}, err
	}
	if j.state.Workers[workerID].State != WorkerActive {
		return InboxDelivery{}, ErrFenced
	}
	dir, err := os.Open(j.jobNoticeDir())
	if err != nil {
		return InboxDelivery{}, err
	}
	defer dir.Close()
	for {
		if err := ctx.Err(); err != nil {
			return InboxDelivery{}, err
		}
		names, err := dir.Readdirnames(16)
		if err != nil && !errors.Is(err, io.EOF) {
			return InboxDelivery{}, err
		}
		for _, name := range names {
			id, ok := strings.CutSuffix(name, ".json")
			if !ok || !validID.MatchString(id) {
				continue
			}
			job := j.state.Jobs[id]
			if !hasJobCompletion(job) || job.CompletionDelivered {
				if err := os.Remove(j.jobNotice(id)); err != nil {
					return InboxDelivery{}, err
				}
				continue
			}
			a := job.Spec.Authorization
			ref := ChatRef{a.WorkspaceID, a.AgentID}
			agent, err := j.readAgent(ref)
			if err != nil {
				return InboxDelivery{}, err
			}
			if agent.WorkerID != workerID {
				continue
			}
			payload, _ := json.Marshal(struct {
				Type       string   `json:"type"`
				JobID      string   `json:"job_id"`
				ExecutorID string   `json:"executor_id"`
				State      JobState `json:"state"`
				ExitCode   *int     `json:"exit_code,omitempty"`
			}{Type: "job_finished", JobID: id, ExecutorID: job.Spec.ExecutorID, State: job.State, ExitCode: jobExitCode(job)})
			return InboxDelivery{ChatRef: ref, Event: protocol.Event{
				ID: "job:" + id, Kind: protocol.ExternalEvent, OriginID: job.Spec.SourceEventID, Payload: payload,
			}}, nil
		}
		if len(names) == 0 {
			return InboxDelivery{}, ErrNotFound
		}
	}
}

func jobExitCode(job Job) *int {
	if job.State == Finished {
		return &job.Result.ExitCode
	}
	return nil
}
func (j *JSON) acknowledgeJobCompletion(ctx context.Context, q ChatReceipt) error {
	j.mu.Lock()
	defer j.mu.Unlock()
	if err := j.check(ctx); err != nil {
		return err
	}
	job := j.state.Jobs[q.MessageID]
	a := job.Spec.Authorization
	if !hasJobCompletion(job) || q.WorkspaceID != a.WorkspaceID || q.AgentID != a.AgentID {
		return ErrNotFound
	}
	agent, err := j.readAgent(q.ChatRef)
	if err != nil {
		return err
	}
	if agent.WorkerID != q.WorkerID || j.state.Workers[q.WorkerID].State != WorkerActive {
		return ErrFenced
	}
	if job.CompletionDelivered {
		return nil
	}
	job.CompletionDelivered = true
	if _, err := j.writeJob(job); err != nil {
		return err
	}
	_ = os.Remove(j.jobNotice(q.MessageID))
	return nil
}

// The terminal job itself is authoritative. A marker can become stale if the
// Store quits before publishing the job or after acknowledging the notice.
func (j *JSON) prepareJobCompletion(job Job) error {
	if hasJobCompletion(job) && !job.CompletionDelivered {
		return jsonfile.Write(j.jobNotice(job.Spec.ID), job.Spec.ID)
	}
	return nil
}
