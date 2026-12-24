package compact_test

import (
	"encoding/json"
	"slices"
	"testing"

	"github.com/akzj/zeroloop/internal/workeragent/compact"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/protocol"
)

func TestBuildMessageBlocksNestsToolResults(t *testing.T) {
	entries := []history.Entry{
		{Seq: 1, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`{"type":"recv_from","from":"user","text":"hi"}`)}},
		{Seq: 2, Message: protocol.Message{Kind: protocol.ToolCall, CallID: "c1", ToolName: "run_bash", Payload: json.RawMessage(`{"command":"ls"}`)}},
		{Seq: 3, Message: protocol.Message{Kind: protocol.ToolResult, CallID: "c1", Payload: json.RawMessage(`{"stdout":"ok"}`)}},
		{Seq: 4, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`{"type":"recv_from","from":"user","text":"next"}`)}},
	}
	blocks := compact.BuildMessageBlocks(entries)
	if len(blocks) != 3 {
		t.Fatalf("blocks=%d want 3: %+v", len(blocks), blocks)
	}
	if blocks[1].Block.CallID != "c1" || len(blocks[1].Block.ToolResults) != 1 || !slices.Equal(blocks[1].Entries, []history.Seq{2, 3}) {
		t.Fatalf("tool nest: %+v", blocks[1])
	}
}
