package compact_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/internal/workeragent/compact"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/protocol"
)

type completer func(string) (string, error)

func (f completer) Complete(_ context.Context, _, user string, _ int, accept func(string) error) error {
	raw, err := f(user)
	if err != nil {
		return err
	}
	return accept(raw)
}

func intent(context.Context, string, int) (string, error) { return `{"intent":"retain middle"}`, nil }

func selectedEntries() []history.Entry {
	entries := []history.Entry{
		{Seq: 1, Message: protocol.Message{Kind: protocol.UserMessage, Payload: mustJSON("current goal")}},
		{Seq: 2, Message: protocol.Message{Kind: protocol.ToolCall, CallID: "done", ToolName: "read_job"}},
		{Seq: 3, Message: protocol.Message{Kind: protocol.AssistantMessage, Payload: mustJSON("keep middle")}},
		{Seq: 4, Message: protocol.Message{Kind: protocol.ToolResult, CallID: "done", Payload: mustJSON("obsolete result")}},
		{Seq: 5, Message: protocol.Message{Kind: protocol.ToolCall, CallID: "pending", ToolName: "read_job"}},
		{Seq: 6, Message: protocol.Message{Kind: protocol.AssistantMessage, Payload: mustJSON("also obsolete")}},
		{Seq: 7, Message: protocol.Message{Kind: protocol.ToolCall, CallID: "late", ToolName: "read_job"}},
	}
	for i := 8; i <= 20; i++ {
		entries = append(entries, history.Entry{Seq: history.Seq(i), Message: protocol.Message{
			Kind: protocol.AssistantMessage, Payload: mustJSON(fmt.Sprintf("message %d", i)),
		}})
	}
	return append(entries,
		history.Entry{Seq: 21, Message: protocol.Message{Kind: protocol.ToolResult, CallID: "late", Payload: mustJSON("new result")}},
		history.Entry{Seq: 22, Message: protocol.Message{Kind: protocol.UserMessage, Payload: mustJSON("new user input")}},
		history.Entry{Seq: 23, Message: protocol.Message{Kind: protocol.ExternalEvent, Payload: mustJSON("new agent input")}},
	)
}

func TestCompactRemovesOnlySelectedBlocks(t *testing.T) {
	calls := 0
	result, err := compact.Compact(t.Context(), compact.Input{RequestIntent: intent,
		PreviousSummary: "retained memory", Entries: selectedEntries(), TotalTokens: 244_800, LastModelInputThrough: 20,
		Completer: completer(func(user string) (string, error) {
			calls++
			if !strings.Contains(user, `"intent":"retain middle"`) || !strings.Contains(user, `"total_tokens":244800`) || !strings.Contains(user, "retained memory") || !strings.Contains(user, "obsolete result") {
				t.Fatal("missing planning inputs")
			}
			var prompt struct {
				Allowed []string `json:"allowed_ids"`
				Blocks  []struct {
					ID        string
					Protected bool
					Reason    string `json:"protection_reason"`
				}
			}
			if err := json.Unmarshal([]byte(user), &prompt); err != nil {
				t.Fatal(err)
			}
			if len(prompt.Allowed) != 17 {
				t.Fatalf("invalid candidates: %v", prompt.Allowed)
			}
			for i, id := range prompt.Allowed {
				if id != fmt.Sprintf("B%d", i+1) {
					t.Fatal("non-contiguous block IDs")
				}
			}
			var reasons []string
			for _, b := range prompt.Blocks {
				if b.Protected {
					if b.ID != "" {
						t.Fatal("protected block has a selectable id")
					}
					reasons = append(reasons, b.Reason)
				}
			}
			if !slices.Equal(reasons, []string{"pending_tool_call", "new_input", "new_input", "new_input"}) {
				t.Fatalf("wrong protections %v", reasons)
			}
			return `{"blocks_to_remove":["B4","B1","B2","B17"]}`, nil
		}),
	})
	if err != nil || calls != 1 || result.Summary != "retained memory" ||
		!slices.Equal(result.BlocksToRemove, []string{"B4", "B1", "B2", "B17"}) || !slices.Equal(result.Remove, []history.Seq{1, 2, 4, 6, 20}) {
		t.Fatalf("result=%+v calls=%d err=%v", result, calls, err)
	}
}

func TestCompactionRejectsInvalidPlans(t *testing.T) {
	for _, ids := range []string{`null`, `["22"]`, `["4"]`, `["5"]`, `["7"]`, `["23"]`, `["B2","B2"]`, `["B18"]`, `["B0"]`, `["99"]`} {
		t.Run(ids, func(t *testing.T) {
			result, err := compact.Compact(t.Context(), compact.Input{RequestIntent: intent,
				Entries: selectedEntries(), LastModelInputThrough: 20,
				Completer: completer(func(string) (string, error) {
					return `{"blocks_to_remove":` + ids + `,"summary":"should not be written"}`, nil
				}),
			})
			if !errors.Is(err, compact.ErrIncomplete) || len(result.Remove) != 0 || result.Summary != "" {
				t.Fatalf("result=%+v err=%v", result, err)
			}
		})
	}
}

func TestCompactionSkipsProtectedHistory(t *testing.T) {
	_, err := compact.Compact(t.Context(), compact.Input{RequestIntent: intent,
		Entries: selectedEntries()[21:],
		Completer: completer(func(string) (string, error) {
			t.Fatal("asked model to remove from a fully protected history")
			return "", nil
		}),
	})
	if !errors.Is(err, compact.ErrNothingToCompact) {
		t.Fatal(err)
	}
}

func TestIntentRequiredBeforeSelection(t *testing.T) {
	for _, raw := range []string{"", `{"intent":" "}`, `{"blocks_to_remove":["1"]}`, `{"intent":"go","keep_from":"1"}`, `{"intent":"ok"} {}`} {
		result, err := compact.Compact(t.Context(), compact.Input{
			Entries: selectedEntries(), LastModelInputThrough: 20,
			RequestIntent: func(context.Context, string, int) (string, error) { return raw, nil },
			Completer:     completer(func(string) (string, error) { t.Fatal("selection after invalid handoff"); return "", nil }),
		})
		if !errors.Is(err, compact.ErrIncomplete) || len(result.Remove) != 0 || result.Summary != "" {
			t.Fatalf("%q: %+v %v", raw, result, err)
		}
	}
}

func TestIntentErrorStopsCompaction(t *testing.T) {
	_, err := compact.Compact(t.Context(), compact.Input{
		Entries: selectedEntries(), LastModelInputThrough: 20,
		RequestIntent: func(context.Context, string, int) (string, error) { return "", context.DeadlineExceeded },
		Completer:     completer(func(string) (string, error) { t.Fatal("unexpected selection"); return "", nil }),
	})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestNewResultProtectsEntireMultiResultBlock(t *testing.T) {
	entries := selectedEntries()
	entries = append(entries, history.Entry{Seq: 24, Message: protocol.Message{Kind: protocol.ToolResult, CallID: "done", Payload: mustJSON("new result")}})
	_, err := compact.Compact(t.Context(), compact.Input{
		Entries: entries, LastModelInputThrough: 20, RequestIntent: intent,
		Completer: completer(func(user string) (string, error) {
			var prompt struct{ Blocks []compact.MessageBlock }
			if json.Unmarshal([]byte(user), &prompt) != nil || !prompt.Blocks[1].Protected || prompt.Blocks[1].ID != "" || len(prompt.Blocks[1].ToolResults) != 2 {
				t.Fatal("multi-result block not protected")
			}
			return `{"blocks_to_remove":["2"]}`, nil
		}),
	})
	if !errors.Is(err, compact.ErrIncomplete) {
		t.Fatal(err)
	}
}
