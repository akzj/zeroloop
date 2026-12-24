package compact_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/internal/workeragent/compact"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/protocol"
)

func TestToolBlocksAreTruncatedForIntent(t *testing.T) {
	big := strings.Repeat("X", 5000)
	payload, _ := json.Marshal(map[string]string{"stdout": big})
	args, _ := json.Marshal(map[string]string{"command": strings.Repeat("echo hi; ", 200)})
	entries := []history.Entry{
		{Seq: 1, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`{"type":"recv_from","from":"user","text":"refactor"}`)}},
		{Seq: 2, Message: protocol.Message{Kind: protocol.ToolCall, CallID: "c1", ToolName: "run_bash", Payload: args}},
		{Seq: 3, Message: protocol.Message{Kind: protocol.ToolResult, CallID: "c1", Payload: payload}},
		{Seq: 4, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`{"type":"recv_from","from":"user","text":"continue"}`)}},
	}
	blocks := compact.BuildMessageBlocks(entries)
	if len(blocks) != 3 {
		t.Fatalf("blocks=%d: %+v", len(blocks), blocks)
	}
	call := blocks[1].Block
	if !strings.Contains(call.Content, "total_chars=") || !strings.Contains(call.Content, "truncated=true") {
		t.Fatalf("tool call should report truncation: %s", call.Content)
	}
	if len(call.Content) > 600 {
		t.Fatalf("tool call content still too large: %d", len(call.Content))
	}
	if len(call.ToolResults) != 1 {
		t.Fatalf("expected nested result: %+v", call)
	}
	res := call.ToolResults[0].Content
	if !strings.Contains(res, "total_chars=") || !strings.Contains(res, "truncated=true") {
		t.Fatalf("tool result should report truncation: %s", res)
	}
	if strings.Count(res, "X") > 500 {
		t.Fatalf("result preview still contains near-full stdout")
	}
	if !strings.Contains(res, "…") {
		t.Fatalf("expected head/tail ellipsis in preview: %s", res)
	}
}

func TestUserAndAssistantStayIntact(t *testing.T) {
	text := "keep the refactor plan: next split compact package"
	entries := []history.Entry{
		{Seq: 1, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`{"type":"recv_from","from":"user","text":"` + text + `"}`)}},
		{Seq: 2, Message: protocol.Message{Kind: protocol.AssistantMessage, Payload: mustJSON(text)}},
	}
	blocks := compact.BuildMessageBlocks(entries)
	if len(blocks) != 2 {
		t.Fatalf("blocks=%d", len(blocks))
	}
	if !strings.Contains(blocks[0].Block.Content, text) {
		t.Fatalf("user text lost: %s", blocks[0].Block.Content)
	}
	if blocks[1].Block.Content != text {
		t.Fatalf("assistant text changed: %s", blocks[1].Block.Content)
	}
}

func mustJSON(s string) json.RawMessage {
	raw, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return raw
}
