package compact_test

import (
	"context"
	"encoding/json"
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

func (s *scriptCompleter) Complete(_ context.Context, system, user string, _ int) (string, error) {
	s.calls = append(s.calls, system[:min(20, len(system))]+"|"+user[:min(40, len(user))])
	if len(s.out) == 0 {
		return "ok", nil
	}
	text := s.out[0]
	s.out = s.out[1:]
	return text, nil
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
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
	comp := &scriptCompleter{out: []string{"INTENT TEXT", "## Memory\n- keep this"}}
	result, err := compact.NewIGC().Compact(t.Context(), compact.Input{
		Entries: entries, Completer: comp, KeepRecentTurns: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.Intent != "INTENT TEXT" || !strings.Contains(result.Summary, "Memory") {
		t.Fatalf("result=%+v", result)
	}
	if result.ContextFrom != 5 {
		t.Fatalf("from=%d want 5", result.ContextFrom)
	}
	if len(comp.out) != 0 || len(comp.calls) != 2 {
		t.Fatalf("calls=%d leftover=%d", len(comp.calls), len(comp.out))
	}
	if result.Details.Mode != "igc" || result.Details.DroppedCount == 0 {
		t.Fatalf("details=%+v", result.Details)
	}
}

func TestIGCIntentFailureSkipsCompact(t *testing.T) {
	entries := []history.Entry{
		{Seq: 1, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`"a"`)}},
		{Seq: 2, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`"b"`)}},
		{Seq: 3, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`"c"`)}},
	}
	comp := &scriptCompleter{out: []string{""}}
	_, err := compact.NewIGC().Compact(t.Context(), compact.Input{
		Entries: entries, Completer: comp, KeepRecentTurns: 1,
	})
	if err == nil || !strings.Contains(err.Error(), "intent") {
		t.Fatalf("err=%v", err)
	}
	if len(comp.calls) != 1 {
		t.Fatalf("should stop after intent: calls=%d", len(comp.calls))
	}
}

func TestIGCBoundedSuffixPreservesOverlappingAndPendingCalls(t *testing.T) {
	entries := []history.Entry{
		{Seq: 1, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`"refactor the parser"`)}},
		{Seq: 2, Message: protocol.Message{Kind: protocol.ToolCall, CallID: "a"}},
		{Seq: 3, Message: protocol.Message{Kind: protocol.ToolCall, CallID: "b"}},
		{Seq: 4, Message: protocol.Message{Kind: protocol.ToolResult, CallID: "a"}},
		{Seq: 5, Message: protocol.Message{Kind: protocol.ToolCall, CallID: "pending"}},
		{Seq: 6, Message: protocol.Message{Kind: protocol.ToolResult, CallID: "b"}},
		{Seq: 7, Message: protocol.Message{Kind: protocol.AssistantMessage, Payload: json.RawMessage(`"next step"`)}},
	}
	comp := &scriptCompleter{}
	result, err := compact.NewIGC().Compact(t.Context(), compact.Input{
		Entries: entries, Completer: comp, KeepRecentEntries: 1,
	})
	if err != nil || result.ContextFrom != 2 || result.Details.DroppedCount != 1 || len(comp.calls) != 2 {
		t.Fatalf("unsafe cut or incomplete compaction: %+v, %v", result, err)
	}
}
