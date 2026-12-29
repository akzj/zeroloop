package workeragent

import (
	"context"

	"github.com/akzj/zeroloop/internal/workeragent/intent"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

// Disabling the tools hides both halves of historical calls from local
// replay and compaction. Original sequence numbers and persisted history stay intact.
func intentHistoryView(h modelcontext.History, enabled bool) modelcontext.History {
	if enabled {
		return h
	}
	return withoutIntents{h}
}

type withoutIntents struct{ modelcontext.History }

func (h withoutIntents) ReadAfter(ctx context.Context, after history.Seq) ([]history.Entry, error) {
	entries, err := h.History.ReadAfter(ctx, 0)
	if err != nil {
		return nil, err
	}
	hidden := map[string]bool{}
	for _, e := range entries {
		if e.Kind == protocol.ToolCall && intent.IsTool(e.ToolName) {
			hidden[e.CallID] = true
		}
	}
	if len(hidden) == 0 && after == 0 {
		return entries, nil
	}
	visible := make([]history.Entry, 0, len(entries))
	for _, e := range entries {
		if e.Seq <= after || ((e.Kind == protocol.ToolCall || e.Kind == protocol.ToolResult) && hidden[e.CallID]) {
			continue
		}
		visible = append(visible, e)
	}
	return visible, nil
}
