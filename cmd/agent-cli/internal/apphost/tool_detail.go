package apphost

import (
	"context"
	"encoding/json"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
	"github.com/akzj/zeroloop/history"
)

// ToolDetail is loaded on demand; full payloads are not included in list snapshots.
type ToolDetail struct {
	Tool       string                `json:"tool"`
	Input      json.RawMessage       `json:"input,omitempty"`
	Result     json.RawMessage       `json:"result,omitempty"`
	Completion json.RawMessage       `json:"completion,omitempty"`
	Job        *agentcli.JobSnapshot `json:"job,omitempty"`
}

func (a *App) ToolDetail(ctx context.Context, seq history.Seq, liveJob string) (ToolDetail, error) {
	return a.ToolDetailFor(ctx, a.Active(), seq, liveJob)
}

func (a *App) ToolDetailFor(ctx context.Context, ref zeroloop.AgentRef, seq history.Seq, liveJob string) (ToolDetail, error) {
	record, err := a.Store.Load(ctx, ref)
	if err != nil {
		return ToolDetail{}, err
	}
	entries, err := a.Store.ReadHistory(ctx, ref, 0, record.Checkpoint.HistoryThrough)
	if err != nil {
		return ToolDetail{}, err
	}
	detail, jobID, err := toolDetailFromHistory(entries, seq, liveJob)
	if err != nil {
		return detail, err
	}
	if jobID != "" && detail.Completion != nil {
		if job, err := a.Host.JobsFor(ref.WorkspaceID).ReadJob(agentcli.JobReadRequest{JobID: jobID}); err == nil {
			detail.Job = &job
		}
	}
	return detail, nil
}

func toolDetailFromHistory(entries []history.Entry, seq history.Seq, liveJob string) (ToolDetail, string, error) {
	var detail ToolDetail
	var callID, jobID string
	if seq == 0 {
		jobID = liveJob
	}
	for _, e := range entries {
		if seq == 0 || e.Seq != seq {
			continue
		}
		switch e.Kind {
		case zeroloop.ToolCall, zeroloop.ToolResult:
			callID = e.CallID
		case zeroloop.ExternalEvent:
			var event agentcli.JobFinishedEvent
			if json.Unmarshal(e.Payload, &event) == nil && event.Type == "job_finished" {
				jobID = event.JobID
			}
		}
		break
	}
	if callID == "" && jobID != "" {
		for _, e := range entries {
			if e.Kind != zeroloop.ToolResult {
				continue
			}
			var result agentcli.JobAccepted
			if json.Unmarshal(e.Payload, &result) == nil && result.JobID == jobID {
				callID = e.CallID
				break
			}
		}
	}
	if callID == "" {
		return detail, "", zeroloop.ErrNotFound
	}
	for _, e := range entries {
		if e.CallID != callID {
			continue
		}
		switch e.Kind {
		case zeroloop.ToolCall:
			detail.Tool, detail.Input = e.ToolName, e.Payload
		case zeroloop.ToolResult:
			detail.Result = e.Payload
			if jobID == "" {
				var result agentcli.JobAccepted
				if json.Unmarshal(e.Payload, &result) == nil {
					jobID = result.JobID
				}
			}
		}
	}
	if detail.Tool == "" {
		return detail, "", zeroloop.ErrNotFound
	}
	if jobID != "" && (detail.Tool == agentcli.BashTool || detail.Tool == agentcli.WorkerTaskTool) {
		for _, e := range entries {
			if e.Kind != zeroloop.ExternalEvent {
				continue
			}
			var event agentcli.JobFinishedEvent
			if json.Unmarshal(e.Payload, &event) == nil && event.Type == "job_finished" && event.JobID == jobID {
				detail.Completion = e.Payload
				break
			}
		}
	}
	return detail, jobID, nil
}
