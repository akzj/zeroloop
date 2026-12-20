package compact

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/akzj/zeroloop/history"
	"github.com/akzj/zeroloop/protocol"
)

// ToolResult is a nested tool output attached to the owning call block.
type ToolResult struct {
	ID      string `json:"id"`
	Content string `json:"content"`
	IsError bool   `json:"isError,omitempty"`
}

// MessageBlock is the unit fed to phase-2 compact (and debug dumps).
type MessageBlock struct {
	ID          string       `json:"id"`
	Role        string       `json:"role"`
	Kind        string       `json:"kind,omitempty"`
	ToolName    string       `json:"tool_name,omitempty"`
	CallID      string       `json:"call_id,omitempty"`
	Content     string       `json:"content"`
	ToolResults []ToolResult `json:"toolResults,omitempty"`
	IsError     bool         `json:"isError,omitempty"`
}

// PositionedBlock tracks the entry span covered by a block (for cut rules).
type PositionedBlock struct {
	Start int `json:"start"`
	End   int `json:"end"`
	Block MessageBlock
}

// BuildMessageBlocks projects history entries into positioned blocks.
// Tool results nest under the matching tool_call/wait by CallID.
func BuildMessageBlocks(entries []history.Entry) []PositionedBlock {
	blocks := make([]PositionedBlock, 0, len(entries))
	calls := make(map[string]int) // callID -> index in blocks
	for i, entry := range entries {
		switch entry.Kind {
		case protocol.ToolResult:
			content := payloadText(entry.Payload)
			tr := ToolResult{ID: seqID(entry.Seq), Content: content, IsError: looksLikeError(entry.Payload)}
			if idx, ok := calls[entry.CallID]; ok && entry.CallID != "" {
				blocks[idx].Block.ToolResults = append(blocks[idx].Block.ToolResults, tr)
				blocks[idx].End = i
				continue
			}
			blocks = append(blocks, PositionedBlock{
				Start: i, End: i,
				Block: MessageBlock{
					ID: seqID(entry.Seq), Role: "tool_result", Kind: string(entry.Kind),
					CallID: entry.CallID, Content: content, IsError: tr.IsError,
				},
			})
		case protocol.ToolCall, protocol.Wait:
			content := toolCallContent(entry)
			if content == "" {
				content = "{}"
			}
			pos := PositionedBlock{
				Start: i, End: i,
				Block: MessageBlock{
					ID: seqID(entry.Seq), Role: "assistant", Kind: string(entry.Kind),
					ToolName: entry.ToolName, CallID: entry.CallID, Content: content,
				},
			}
			blocks = append(blocks, pos)
			if entry.CallID != "" {
				calls[entry.CallID] = len(blocks) - 1
			}
		case protocol.AssistantMessage:
			content := payloadText(entry.Payload)
			if content == "" {
				continue
			}
			blocks = append(blocks, PositionedBlock{
				Start: i, End: i,
				Block: MessageBlock{
					ID: seqID(entry.Seq), Role: "assistant", Kind: string(entry.Kind), Content: content,
				},
			})
		case protocol.UserMessage, protocol.ExternalEvent:
			role := "user"
			if entry.Kind == protocol.ExternalEvent {
				role = "external"
			}
			content := entryContent(entry)
			if content == "" {
				continue
			}
			blocks = append(blocks, PositionedBlock{
				Start: i, End: i,
				Block: MessageBlock{
					ID: seqID(entry.Seq), Role: role, Kind: string(entry.Kind), Content: content,
				},
			})
		}
	}
	return blocks
}

func seqID(seq history.Seq) string {
	return strconv.FormatUint(uint64(seq), 10)
}

func payloadText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	return strings.TrimSpace(string(raw))
}

func toolCallContent(entry history.Entry) string {
	name := entry.ToolName
	if name == "" {
		name = string(entry.Kind)
	}
	args := payloadText(entry.Payload)
	if args == "" {
		args = "{}"
	}
	return name + " " + args
}

func entryContent(entry history.Entry) string {
	var env struct {
		Type  string `json:"type"`
		From  string `json:"from"`
		Text  string `json:"text"`
		To    string `json:"to"`
		Image string `json:"image"`
	}
	if json.Unmarshal(entry.Payload, &env) == nil && (env.From != "" || env.Text != "" || env.Type != "") {
		switch {
		case env.From != "":
			text := env.Text
			if env.Image != "" && text == "" {
				text = "(image)"
			} else if env.Image != "" {
				text += " (has image)"
			}
			return "recv_from " + env.From + ": " + text
		case env.To != "":
			return "send_to " + env.To + ": " + env.Text
		case env.Type != "":
			return env.Type + " " + payloadText(entry.Payload)
		}
	}
	return payloadText(entry.Payload)
}

func looksLikeError(raw json.RawMessage) bool {
	var m map[string]any
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	if v, ok := m["error"]; ok && v != nil && v != "" && v != false {
		return true
	}
	if v, ok := m["ok"]; ok && v == false {
		return true
	}
	return false
}

// IsTurnStart reports whether the entry at index is a natural turn boundary
// (user / external inbound).
func IsTurnStart(entries []history.Entry, index int) bool {
	if index < 0 || index >= len(entries) {
		return false
	}
	switch entries[index].Kind {
	case protocol.UserMessage, protocol.ExternalEvent:
		return true
	default:
		return false
	}
}

// TurnStart walks left to the nearest turn start at or before index.
func TurnStart(entries []history.Entry, index int) int {
	for i := index; i >= 0; i-- {
		if IsTurnStart(entries, i) {
			return i
		}
	}
	return 0
}

// ChooseBoundary picks the first entry index to keep. keepRecentTurns counts
// user/external turns from the end. Spanning tool blocks pull the cut left.
func ChooseBoundary(entries []history.Entry, positioned []PositionedBlock, keepRecentTurns int) (int, error) {
	if keepRecentTurns <= 0 {
		keepRecentTurns = 2
	}
	if len(entries) == 0 {
		return 0, ErrNothingToCompact
	}
	boundary := len(entries)
	turns := 0
	for i := len(entries) - 1; i >= 0; i-- {
		if IsTurnStart(entries, i) {
			turns++
			boundary = i
			if turns >= keepRecentTurns {
				break
			}
		}
	}
	if turns == 0 {
		// No user turns — keep a trailing slice of half the entries (min 1).
		boundary = len(entries) / 2
	}
	boundary = TurnStart(entries, boundary)
	for _, p := range positioned {
		if p.Start < boundary && p.End >= boundary {
			boundary = TurnStart(entries, p.Start)
		}
	}
	if boundary <= 0 {
		return 0, ErrNothingToCompact
	}
	return boundary, nil
}
