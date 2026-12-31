package modelcontext

import (
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/protocol"
)

type ProtectionReason string

const (
	NewInput        ProtectionReason = "new_input"
	PendingToolCall ProtectionReason = "pending_tool_call"
)

// ProtectedEntries identifies unprocessed inputs and the calls their results
// depend on. Calls with no result need to stay visible for eventual delivery.
func ProtectedEntries(entries []history.Entry, lastInputThrough history.Seq) map[history.Seq]ProtectionReason {
	type call struct {
		seq     history.Seq
		pending bool
	}
	calls := make(map[string]call)
	protected := make(map[history.Seq]ProtectionReason)
	for _, entry := range entries {
		switch entry.Kind {
		case protocol.ToolCall, protocol.LegacyWait:
			if entry.CallID != "" {
				calls[entry.CallID] = call{seq: entry.Seq, pending: entry.Kind == protocol.ToolCall}
			}
		case protocol.ToolResult:
			if c, ok := calls[entry.CallID]; ok {
				if entry.Seq > lastInputThrough {
					protected[c.seq] = NewInput
				}
				delete(calls, entry.CallID)
			}
			if entry.Seq > lastInputThrough {
				protected[entry.Seq] = NewInput
			}
		case protocol.UserMessage, protocol.ExternalEvent:
			if entry.Seq > lastInputThrough {
				protected[entry.Seq] = NewInput
			}
		}
	}
	for _, c := range calls {
		if c.pending {
			protected[c.seq] = PendingToolCall
		}
	}
	return protected
}
