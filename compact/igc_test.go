package compact_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/compact"
	"github.com/akzj/zeroloop/history"
	"github.com/akzj/zeroloop/protocol"
)

type scriptCompleter struct {
	calls []string
	out   []string
}

func (s *scriptCompleter) Complete(_ context.Context, _, user string, _ int) (string, error) {
	s.calls = append(s.calls, user)
	if len(s.out) == 0 {
		return "ok", nil
	}
	text := s.out[0]
	s.out = s.out[1:]
	return text, nil
}

func TestIGCTwoPhases(t *testing.T) {
	entries := make([]history.Entry, 0, 6)
	for i := 1; i <= 6; i++ {
		kind := protocol.AssistantMessage
		payload := json.RawMessage(`"note"`)
		if i%2 == 1 {
			kind = protocol.UserMessage
			payload = json.RawMessage(`{"type":"recv_from","from":"user","text":"turn"}`)
		}
		entries = append(entries, history.Entry{Seq: history.Seq(i), Message: protocol.Message{Kind: kind, Payload: payload}})
	}
	comp := &scriptCompleter{out: []string{`{"keep_from":"6","intent":"INTENT TEXT"}`, "## Memory\n- keep this"}}
	result, err := compact.NewIGC().Compact(t.Context(), compact.Input{
		Entries: entries, Completer: comp,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Intent != "INTENT TEXT" || !strings.Contains(result.Summary, "Memory") {
		t.Fatalf("result=%+v", result)
	}
	if result.ContextFrom != 6 {
		t.Fatalf("from=%d want 6 (the model may choose a cut within the latest turn)", result.ContextFrom)
	}
	if len(comp.out) != 0 || len(comp.calls) != 2 {
		t.Fatalf("calls=%d leftover=%d", len(comp.calls), len(comp.out))
	}
	if result.Details.Mode != "igc" || result.Details.DroppedCount != 5 || result.Details.RequestedKeepFrom != "6" {
		t.Fatalf("details=%+v", result.Details)
	}
	var summarize struct {
		Intent string                 `json:"intent"`
		Blocks []compact.MessageBlock `json:"blocks"`
	}
	if err := json.Unmarshal([]byte(comp.calls[1]), &summarize); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(comp.calls[0], "history://6") || summarize.Intent != "INTENT TEXT" ||
		len(summarize.Blocks) != 5 || summarize.Blocks[4].ID != "5" {
		t.Fatalf("planner should see everything; summarizer should see only the removed prefix: %+v", summarize)
	}
}

func TestIGCInvalidOrNoOpPlanSkipsCompact(t *testing.T) {
	entries := []history.Entry{
		{Seq: 1, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`"a"`)}},
		{Seq: 2, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`"b"`)}},
		{Seq: 3, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`"c"`)}},
	}
	for _, tt := range []struct {
		plan string
		err  error
	}{
		{``, compact.ErrIncomplete},
		{`{"keep_from":"2"}`, compact.ErrIncomplete},
		{`{"keep_from":"99","intent":"a missing block"}`, compact.ErrIncomplete},
		{`{"keep_from":"all","intent":"keep the originals"}`, compact.ErrNothingToCompact},
		{`{"keep_from":"1","intent":"keep from the first block"}`, compact.ErrNothingToCompact},
	} {
		comp := &scriptCompleter{out: []string{tt.plan}}
		_, err := compact.NewIGC().Compact(t.Context(), compact.Input{
			Entries: entries, Completer: comp,
		})
		if !errors.Is(err, tt.err) || len(comp.calls) != 1 {
			t.Errorf("plan %q should stop before summarizing: calls=%d err=%v, want %v", tt.plan, len(comp.calls), err, tt.err)
		}
	}
}

func TestIGCCanSummarizeOnlyTheLatestMessage(t *testing.T) {
	entries := []history.Entry{
		{Seq: 42, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`"only message"`)}},
	}
	comp := &scriptCompleter{out: []string{"```json\n{\"keep_from\":\"none\",\"intent\":\"summarize everything\"}\n```", "saved memory"}}
	result, err := compact.NewIGC().Compact(t.Context(), compact.Input{Entries: entries, Completer: comp})
	if err != nil || result.ContextFrom != 43 || result.Details.Boundary != 1 || result.Details.DroppedCount != 1 {
		t.Fatalf("expected summary-only context after the last entry: %+v, %v", result, err)
	}
}

func TestIGCModelCutPreservesOverlappingAndPendingCalls(t *testing.T) {
	entries := []history.Entry{
		{Seq: 1, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`"refactor the parser"`)}},
		{Seq: 2, Message: protocol.Message{Kind: protocol.ToolCall, CallID: "a"}},
		{Seq: 3, Message: protocol.Message{Kind: protocol.ToolCall, CallID: "b"}},
		{Seq: 4, Message: protocol.Message{Kind: protocol.ToolResult, CallID: "a"}},
		{Seq: 5, Message: protocol.Message{Kind: protocol.ToolCall, CallID: "pending"}},
		{Seq: 6, Message: protocol.Message{Kind: protocol.ToolResult, CallID: "b"}},
		{Seq: 7, Message: protocol.Message{Kind: protocol.AssistantMessage, Payload: json.RawMessage(`"next step"`)}},
	}
	for _, plan := range []string{
		`{"keep_from":"7","intent":"preserve the final note"}`,
		`{"keep_from":"none","intent":"compress all"}`,
	} {
		comp := &scriptCompleter{out: []string{plan, "memory"}}
		result, err := compact.NewIGC().Compact(t.Context(), compact.Input{Entries: entries, Completer: comp})
		if err != nil || result.ContextFrom != 2 || result.Details.DroppedCount != 1 || len(comp.calls) != 2 {
			t.Errorf("plan %q made an unsafe cut: %+v, %v", plan, result, err)
		}
	}
}
