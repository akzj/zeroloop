package compact_test

import (
	"encoding/json"
	"testing"

	"github.com/akzj/zeroloop/compact"
	"github.com/akzj/zeroloop/history"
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
	if blocks[1].Block.CallID != "c1" || len(blocks[1].Block.ToolResults) != 1 || blocks[1].End != 2 {
		t.Fatalf("tool nest: %+v", blocks[1])
	}
	boundary, err := compact.ChooseBoundary(entries, blocks, 1)
	if err != nil {
		t.Fatal(err)
	}
	if boundary != 3 {
		t.Fatalf("boundary=%d want 3", boundary)
	}
	for _, p := range blocks {
		if p.Start < boundary && p.End >= boundary {
			t.Fatalf("split block at boundary %d: %+v", boundary, p)
		}
	}
}

func TestChooseBoundaryNothingToCompact(t *testing.T) {
	entries := []history.Entry{
		{Seq: 1, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`"only"`)}},
	}
	blocks := compact.BuildMessageBlocks(entries)
	if _, err := compact.ChooseBoundary(entries, blocks, 2); err != compact.ErrNothingToCompact {
		t.Fatalf("err=%v", err)
	}
}
