package apphost

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/history"
)

func TestToolDetailPairsCallResultAndCompletion(t *testing.T) {
	input := json.RawMessage(`{"name":"check","command":"pwd"}`)
	result := json.RawMessage(`{"job_id":"job_1","async":true}`)
	done := json.RawMessage(`{"type":"job_finished","job_id":"job_1","exit_code":0}`)
	entries := []history.Entry{
		{Seq: 1, Message: zeroloop.Message{Kind: zeroloop.ToolCall, ToolName: "run_bash", CallID: "c1", Payload: input}},
		{Seq: 2, Message: zeroloop.Message{Kind: zeroloop.ToolResult, CallID: "c1", Payload: result}},
		{Seq: 3, Message: zeroloop.Message{Kind: zeroloop.ExternalEvent, Payload: done}},
	}
	for seq := range history.Seq(4) {
		detail, id, err := toolDetailFromHistory(entries, seq, "job_1")
		if err != nil || id != "job_1" || detail.Tool != "run_bash" || string(detail.Input) != string(input) || string(detail.Result) != string(result) || string(detail.Completion) != string(done) {
			t.Fatalf("seq %d: %+v, id=%q, err=%v", seq, detail, id, err)
		}
	}
	pending, _, err := toolDetailFromHistory(entries[:1], 1, "")
	if err != nil || pending.Result != nil || string(pending.Input) != string(input) {
		t.Fatalf("pending: %+v, %v", pending, err)
	}
	if _, _, err := toolDetailFromHistory(entries, 99, "job_1"); !errors.Is(err, zeroloop.ErrNotFound) {
		t.Fatalf("invalid sequence: %v", err)
	}
}
