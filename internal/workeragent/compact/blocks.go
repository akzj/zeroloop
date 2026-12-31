package compact

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

// ToolResult is a nested tool output attached to the owning call block.
type ToolResult struct {
	Content string `json:"content"`
	IsError bool   `json:"isError,omitempty"`
}

// MessageBlock is the unit fed to phase-2 compact (and debug dumps).
type MessageBlock struct {
	Phase            protocol.AssistantPhase       `json:"phase,omitempty"`
	Protected        bool                          `json:"protected,omitempty"`
	ProtectionReason modelcontext.ProtectionReason `json:"protection_reason,omitempty"`
	ID               string                        `json:"id,omitempty"`
	Role             string                        `json:"role"`
	Kind             string                        `json:"kind,omitempty"`
	ToolName         string                        `json:"tool_name,omitempty"`
	Content          string                        `json:"content"`
	ToolResults      []ToolResult                  `json:"toolResults,omitempty"`
	IsError          bool                          `json:"isError,omitempty"`
}

// PositionedBlock lists the exact history entries owned by a block.
type PositionedBlock struct {
	Entries []history.Seq `json:"entries"`
	Block   MessageBlock  `json:"block"`
}

// BuildMessageBlocks projects history entries into positioned blocks using
// DefaultPreviewLimits. Tool I/O is truncated to intent-sized previews.
func BuildMessageBlocks(entries []history.Entry) []PositionedBlock {
	return BuildMessageBlocksLimited(entries, DefaultPreviewLimits())
}

// BuildMessageBlocksLimited is like BuildMessageBlocks with explicit preview budgets.
// Tool results nest under the matching tool_call by CallID. Wait and job events stand alone.
func BuildMessageBlocksLimited(entries []history.Entry, limits PreviewLimits) []PositionedBlock {
	return buildBlocks(entries, limits, nil)
}

func buildBlocks(entries []history.Entry, limits PreviewLimits, protection map[history.Seq]modelcontext.ProtectionReason) []PositionedBlock {
	if limits.ToolCallChars <= 0 || limits.ToolResultChars <= 0 || limits.ToolResultErrChars <= 0 {
		d := DefaultPreviewLimits()
		if limits.ToolCallChars <= 0 {
			limits.ToolCallChars = d.ToolCallChars
		}
		if limits.ToolResultChars <= 0 {
			limits.ToolResultChars = d.ToolResultChars
		}
		if limits.ToolResultErrChars <= 0 {
			limits.ToolResultErrChars = d.ToolResultErrChars
		}
	}
	blocks := make([]PositionedBlock, 0, len(entries))
	calls := make(map[string]int) // callID -> index in blocks
	for _, entry := range entries {
		switch entry.Kind {
		case protocol.ToolResult:
			isErr := looksLikeError(entry.Payload)
			budget := limits.ToolResultChars
			if isErr {
				budget = limits.ToolResultErrChars
			}
			content := formatProjected("tool_result", projectText(payloadText(entry.Payload), budget))
			tr := ToolResult{Content: content, IsError: isErr}
			if idx, ok := calls[entry.CallID]; ok && entry.CallID != "" {
				blocks[idx].Block.ToolResults = append(blocks[idx].Block.ToolResults, tr)
				blocks[idx].Entries = append(blocks[idx].Entries, entry.Seq)
				continue
			}
			blocks = append(blocks, PositionedBlock{
				Entries: []history.Seq{entry.Seq},
				Block: MessageBlock{
					Role: "tool_result", Kind: string(entry.Kind),
					Content: content, IsError: isErr,
				},
			})
		case protocol.ToolCall, protocol.LegacyWait:
			content := toolCallContentProjected(entry, limits.ToolCallChars)
			pos := PositionedBlock{
				Entries: []history.Seq{entry.Seq},
				Block: MessageBlock{
					Role: "assistant", Kind: string(entry.Kind),
					ToolName: entry.ToolName, Content: content,
				},
			}
			blocks = append(blocks, pos)
			if entry.Kind == protocol.ToolCall && entry.CallID != "" {
				calls[entry.CallID] = len(blocks) - 1
			}
		case protocol.AssistantMessage:
			content := payloadText(entry.Payload)
			if content == "" {
				continue
			}
			blocks = append(blocks, PositionedBlock{
				Entries: []history.Seq{entry.Seq},
				Block: MessageBlock{
					Role: "assistant", Kind: string(entry.Kind), Phase: entry.Phase, Content: content,
				},
			})
		case protocol.UserMessage, protocol.ExternalEvent:
			role := "user"
			if entry.Kind == protocol.ExternalEvent {
				role = "external"
			}
			content := entryContent(entry)
			blocks = append(blocks, PositionedBlock{
				Entries: []history.Seq{entry.Seq},
				Block: MessageBlock{
					Role: role, Kind: string(entry.Kind), Content: content,
				},
			})
		}
	}
	numberBlocks(blocks, protection)
	return blocks
}

// Block IDs belong to this selection only. Raw history positions stay local.
func numberBlocks(blocks []PositionedBlock, protection map[history.Seq]modelcontext.ProtectionReason) {
	n := 0
	for i := range blocks {
		b := &blocks[i]
		b.Block.ID = ""
		for _, seq := range b.Entries {
			if reason := protection[seq]; reason != "" {
				b.Block.ProtectionReason = reason
				b.Block.Protected = true
				break
			}
		}
		if !b.Block.Protected {
			n++
			b.Block.ID = "B" + strconv.Itoa(n)
		}
	}
}

func selectionBlocks(entries []history.Entry, protection map[history.Seq]modelcontext.ProtectionReason) []PositionedBlock {
	return buildBlocks(entries, DefaultPreviewLimits(), protection)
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

func toolCallContentProjected(entry history.Entry, limit int) string {
	name := entry.ToolName
	if name == "" {
		name = string(entry.Kind)
	}
	args := payloadText(entry.Payload)
	if args == "" {
		args = "{}"
	}
	p := projectText(args, limit)
	return formatProjected(name, p)
}

func entryContent(entry history.Entry) string {
	var env struct {
		Type   string `json:"type"`
		From   string `json:"from"`
		Text   string `json:"text"`
		To     string `json:"to"`
		Image  string `json:"image"`
		Images *struct {
			Count int `json:"count"`
		} `json:"images"`
	}
	if json.Unmarshal(entry.Payload, &env) != nil {
		return payloadText(entry.Payload)
	}
	if env.Images != nil {
		if env.Images.Count == 0 {
			return "[encrypted user message; body not included in summary]"
		}
		return env.Text + " [" + strconv.Itoa(env.Images.Count) + " encrypted images; pixels not included in summary]"
	}
	if env.From != "" || env.Text != "" || env.Type != "" {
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
