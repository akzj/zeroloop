package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

const (
	agentEventsPageSize = 32
	agentEventsHistory  = 1000
)

// SetAgentHints installs a bounded, best-effort sink. The caller owns the
// channel and must keep it open until detached. No I/O runs under the lock.
func (j *JSON) SetAgentHints(out chan<- centerprotocol.AgentHint) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.hints = out
}

func (j *JSON) hint(kind, ws, agent string) {
	select {
	case j.hints <- centerprotocol.AgentHint{Type: kind, WorkspaceID: ws, AgentID: agent}:
	default:
	}
}

func (j *JSON) ReadAgentEvents(ctx context.Context, q centerprotocol.AgentEventsRequest) (centerprotocol.AgentEvents, error) {
	if !validSubject(q.Owner) || q.After != nil && *q.After < 0 ||
		q.ToolsVersion != "" && len(q.ToolsVersion) != sha256.Size*2 {
		return centerprotocol.AgentEvents{}, storeprotocol.ErrInvalid
	}

	j.mu.Lock()
	defer j.mu.Unlock()
	var out centerprotocol.AgentEvents
	if err := j.check(ctx); err != nil {
		return out, err
	}
	ws, err := j.readWorkspace(q.Ref.WorkspaceID)
	if err != nil {
		return out, err
	}
	if ws.Owner != q.Owner {
		return out, storeprotocol.ErrNotFound
	}
	a, err := ws.agent(q.Ref.AgentID)
	if err != nil {
		return out, err
	}
	start := max(0, len(a.Messages)-agentEventsHistory)
	if q.After != nil {
		start = *q.After
		if start > len(a.Messages) || q.ReceivedThrough > ws.ReceivedThrough {
			return out, storeprotocol.ErrConflict
		}
	}
	if q.ToolsVersion == "" || q.After == nil || start < len(a.Messages) || q.ReceivedThrough != ws.ReceivedThrough {
		page := ws.messagePage(a, start, agentEventsPageSize)
		out.Page = &page
		out.More = page.Next < len(a.Messages)
	}

	tools := j.toolCalls(ws, a)
	raw, err := json.Marshal(tools)
	if err != nil {
		return out, err
	}
	version := sha256.Sum256(raw)
	out.ToolsVersion = hex.EncodeToString(version[:])
	if out.ToolsVersion != q.ToolsVersion {
		out.Tools = &tools
	}
	return out, nil
}
