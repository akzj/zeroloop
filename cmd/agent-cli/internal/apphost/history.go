package apphost

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/history"
)

// ChatItem is a UI-friendly view of committed agent history.
type ChatItem struct {
	Seq    uint64 `json:"seq"`
	Role   string `json:"role"` // user | assistant | tool | system
	Kind   string `json:"kind"`
	Text   string `json:"text"`
	Tool   string `json:"tool,omitempty"`
	CallID string `json:"call_id,omitempty"`
}

// ChatHistory returns committed history for the active agent as chat items.
func (a *App) ChatHistory(ctx context.Context) ([]ChatItem, error) {
	return a.ChatHistoryFor(ctx, a.Active())
}

// ChatHistoryFor returns committed history for a specific agent.
func (a *App) ChatHistoryFor(ctx context.Context, ref zeroloop.AgentRef) ([]ChatItem, error) {
	record, err := a.Store.Load(ctx, ref)
	if err != nil {
		return nil, err
	}
	through := record.Checkpoint.HistoryThrough
	if through == 0 {
		return []ChatItem{}, nil
	}
	entries, err := a.Store.ReadHistory(ctx, ref, 0, through)
	if err != nil {
		return nil, err
	}
	out := make([]ChatItem, 0, len(entries))
	for _, entry := range entries {
		if item, ok := chatItemFromEntry(entry); ok {
			out = append(out, item)
		}
	}
	return out, nil
}

func chatItemFromEntry(entry history.Entry) (ChatItem, bool) {
	item := ChatItem{
		Seq:    uint64(entry.Seq),
		Kind:   string(entry.Kind),
		CallID: entry.CallID,
		Tool:   entry.ToolName,
	}
	switch entry.Kind {
	case zeroloop.UserMessage:
		item.Role = "user"
		item.Text = decodeTextPayload(entry.Payload)
		if item.Text == "" {
			return ChatItem{}, false
		}
		return item, true
	case zeroloop.AssistantMessage:
		item.Role = "assistant"
		item.Text = decodeTextPayload(entry.Payload)
		if item.Text == "" {
			return ChatItem{}, false
		}
		return item, true
	case zeroloop.ToolCall:
		item.Role = "tool"
		name := entry.ToolName
		if name == "" {
			name = "tool"
		}
		item.Tool = name
		item.Text = fmt.Sprintf("call %s %s", name, entry.CallID)
		return item, true
	case zeroloop.ToolResult:
		item.Role = "tool"
		summary := summarizeJSONPayload(entry.Payload)
		item.Text = fmt.Sprintf("result %s %s", entry.CallID, summary)
		return item, true
	case zeroloop.ExternalEvent:
		item.Role = "system"
		var msg struct {
			Type string `json:"type"`
			From string `json:"from"`
			Text string `json:"text"`
		}
		if json.Unmarshal(entry.Payload, &msg) == nil && msg.Type == "agent_message" && msg.Text != "" {
			item.Text = fmt.Sprintf("from %s: %s", msg.From, msg.Text)
			return item, true
		}
		item.Text = "event " + summarizeJSONPayload(entry.Payload)
		return item, true
	case zeroloop.Wait:
		return ChatItem{}, false
	default:
		item.Role = "system"
		item.Text = string(entry.Kind) + " " + summarizeJSONPayload(entry.Payload)
		return item, true
	}
}

func decodeTextPayload(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	return strings.TrimSpace(string(raw))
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
		for _, key := range []string{"type", "job_id", "name", "status", "error"} {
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
