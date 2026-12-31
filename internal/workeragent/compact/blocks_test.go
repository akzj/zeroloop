package compact_test

import (
	"encoding/json"
	"slices"
	"strings"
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
	if blocks[1].Block.ID != "B2" || len(blocks[1].Block.ToolResults) != 1 || !slices.Equal(blocks[1].Entries, []history.Seq{2, 3}) {
		t.Fatalf("tool nest: %+v", blocks[1])
	}
}

func TestCallsToSameJobAreIndependent(t *testing.T) {
	const result = `{"executor_id":"edge","job_id":"job"}`
	entries := []history.Entry{
		{Seq: 300, Message: protocol.Message{Kind: protocol.ToolCall, ToolName: "exec_command", CallID: "private-call"}},
		{Seq: 301, Message: protocol.Message{Kind: protocol.ExternalEvent, Payload: json.RawMessage(`{"type":"job_result_unknown","executor_id":"edge","job_id":"job"}`)}},
		{Seq: 302, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(result)}},
		{Seq: 303, Message: protocol.Message{Kind: protocol.ToolResult, CallID: "private-call", Payload: json.RawMessage(result)}},
		{Seq: 700, Message: protocol.Message{Kind: protocol.ToolCall, ToolName: "read_job", CallID: "read"}},
		{Seq: 701, Message: protocol.Message{Kind: protocol.ExternalEvent, Payload: json.RawMessage(`{"type":"job_finished","executor_id":"edge","job_id":"job"}`)}},
		{Seq: 702, Message: protocol.Message{Kind: protocol.ToolResult, CallID: "read", Payload: json.RawMessage(result)}},
		{Seq: 710, Message: protocol.Message{Kind: protocol.ToolCall, ToolName: "read_job", CallID: "latest"}},
		{Seq: 711, Message: protocol.Message{Kind: protocol.LegacyWait, CallID: "wait"}},
		{Seq: 712, Message: protocol.Message{Kind: protocol.ToolResult, CallID: "latest", Payload: json.RawMessage(result)}},
	}
	r, err := compact.Compact(t.Context(), compact.Input{Entries: entries, LastModelInputThrough: 711, RequestIntent: intent, Completer: completer(func(user string) (string, error) {
		var p struct {
			Blocks  []compact.MessageBlock
			Allowed []string `json:"allowed_ids"`
		}
		if err := json.Unmarshal([]byte(user), &p); err != nil {
			t.Fatal(err)
		}
		if len(p.Blocks) != 7 || !slices.Equal(p.Allowed, []string{"B1", "B2", "B3", "B4", "B5", "B6"}) {
			t.Fatalf("unexpected blocks %+v", p)
		}
		for i, kind := range []protocol.MessageKind{protocol.ToolCall, protocol.ExternalEvent, protocol.UserMessage, protocol.ToolCall, protocol.ExternalEvent, protocol.ToolCall, protocol.LegacyWait} {
			b := p.Blocks[i]
			if b.Kind != string(kind) || b.Protected != (i == 5) || (b.ID == "") != b.Protected {
				t.Fatalf("block %d: %+v", i, b)
			}
			if kind == protocol.ToolCall && (len(b.ToolResults) != 1 || !strings.Contains(b.ToolResults[0].Content, "job_id")) {
				t.Fatalf("missing result for block %d", i)
			}
		}
		if strings.Contains(user, "private-call") || strings.Contains(user, `"entries":`) || strings.Contains(user, `"id":"303"`) {
			t.Fatal("internal identifiers exposed")
		}
		return `{"blocks_to_remove":["B4"]}`, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.Remove, []history.Seq{700, 702}) {
		t.Fatalf("expected only the old read and its result, got %v", r.Remove)
	}
}
