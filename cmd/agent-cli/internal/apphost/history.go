package apphost

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
	"github.com/akzj/zeroloop/history"
)

// HistoryItem is a UI projection of one committed history entry.
//
// History is a tool/event stream, not a chat log. The WebUI filters this stream:
// recv_from(from=user) and send_to(to=user) become the human-facing column;
// other tools and peer traffic are activity lines.
type HistoryItem struct {
	Seq    uint64 `json:"seq"`
	Role   string `json:"role"` // user | agent | tool | system
	Kind   string `json:"kind"`
	Text   string `json:"text"`
	Tool   string `json:"tool,omitempty"`
	CallID string `json:"call_id,omitempty"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
}

// ChatItem is a deprecated alias for HistoryItem.
type ChatItem = HistoryItem

// HistoryView returns committed history for the active agent as stream items.
func (a *App) HistoryView(ctx context.Context) ([]HistoryItem, error) {
	return a.HistoryViewFor(ctx, a.Active())
}

// ChatHistory is a deprecated alias for HistoryView.
func (a *App) ChatHistory(ctx context.Context) ([]HistoryItem, error) {
	return a.HistoryView(ctx)
}

// HistoryViewFor returns committed history for a specific agent.
func (a *App) HistoryViewFor(ctx context.Context, ref zeroloop.AgentRef) ([]HistoryItem, error) {
	record, err := a.Store.Load(ctx, ref)
	if err != nil {
		return nil, err
	}
	through := record.Checkpoint.HistoryThrough
	if through == 0 {
		return []HistoryItem{}, nil
	}
	entries, err := a.Store.ReadHistory(ctx, ref, 0, through)
	if err != nil {
		return nil, err
	}
	out := make([]HistoryItem, 0, len(entries))
	for _, entry := range entries {
		if item, ok := historyItemFromEntry(entry); ok {
			out = append(out, item)
		}
	}
	return out, nil
}

// ChatHistoryFor is a deprecated alias for HistoryViewFor.
func (a *App) ChatHistoryFor(ctx context.Context, ref zeroloop.AgentRef) ([]HistoryItem, error) {
	return a.HistoryViewFor(ctx, ref)
}

func historyItemFromEntry(entry history.Entry) (HistoryItem, bool) {
	item := HistoryItem{
		Seq:    uint64(entry.Seq),
		Kind:   string(entry.Kind),
		CallID: entry.CallID,
		Tool:   entry.ToolName,
	}
	switch entry.Kind {
	case zeroloop.UserMessage, zeroloop.ExternalEvent:
		if ev, ok := agentcli.ParseRecvFrom(entry.Payload); ok {
			item.From = ev.From
			item.Text = ev.Text
			if ev.From == agentcli.UserID {
				item.Role = "user"
			} else {
				item.Role = "system"
				item.Text = fmt.Sprintf("recv_from %s: %s", ev.From, ev.Text)
			}
			return item, true
		}
		if entry.Kind == zeroloop.ExternalEvent {
			item.Role = "system"
			item.Text = "event " + summarizeJSONPayload(entry.Payload)
			return item, true
		}
		return HistoryItem{}, false
	case zeroloop.AssistantMessage:
		// Not a user-facing channel; answers must go through send_to.
		return HistoryItem{}, false
	case zeroloop.ToolCall:
		name := entry.ToolName
		if name == "" {
			name = "tool"
		}
		item.Tool = name
		if name == agentcli.SendToTool {
			var req agentcli.SendToRequest
			if json.Unmarshal(entry.Payload, &req) == nil && req.Text != "" {
				item.To = req.To
				if req.To == agentcli.UserID {
					item.Role = "agent"
					item.Text = req.Text
					return item, true
				}
				item.Role = "system"
				item.Text = fmt.Sprintf("send_to %s: %s", req.To, req.Text)
				return item, true
			}
		}
		item.Role = "tool"
		item.Text = fmt.Sprintf("call %s %s", name, entry.CallID)
		return item, true
	case zeroloop.ToolResult:
		var delivered agentcli.SendToResult
		if json.Unmarshal(entry.Payload, &delivered) == nil && delivered.Status != "" && delivered.To != "" {
			return HistoryItem{}, false
		}
		item.Role = "tool"
		summary := summarizeJSONPayload(entry.Payload)
		item.Text = fmt.Sprintf("result %s %s", entry.CallID, summary)
		return item, true
	case zeroloop.Wait:
		return HistoryItem{}, false
	default:
		item.Role = "system"
		item.Text = string(entry.Kind) + " " + summarizeJSONPayload(entry.Payload)
		return item, true
	}
}

func summarizeJSONPayload(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return truncate(text, 160)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err == nil {
		parts := make([]string, 0, 4)
		for _, key := range []string{"type", "job_id", "name", "status", "error", "from", "to"} {
			if v, ok := obj[key]; ok {
				parts = append(parts, fmt.Sprintf("%s=%v", key, v))
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, " ")
		}
	}
	return truncate(string(raw), 160)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
