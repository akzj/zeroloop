package apphost

import (
	"encoding/json"
	"testing"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/history"
)

func TestChatItemFromEntry(t *testing.T) {
	user, ok := chatItemFromEntry(history.Entry{
		Seq: 1, Message: zeroloop.Message{Kind: zeroloop.UserMessage, Payload: json.RawMessage(`"hi"`)},
	})
	if !ok || user.Role != "user" || user.Text != "hi" || user.Seq != 1 {
		t.Fatalf("user: %+v ok=%v", user, ok)
	}
	asst, ok := chatItemFromEntry(history.Entry{
		Seq: 2, Message: zeroloop.Message{Kind: zeroloop.AssistantMessage, Payload: json.RawMessage(`"hello"`)},
	})
	if !ok || asst.Role != "assistant" || asst.Text != "hello" {
		t.Fatalf("assistant: %+v ok=%v", asst, ok)
	}
	if _, ok := chatItemFromEntry(history.Entry{
		Seq: 3, Message: zeroloop.Message{Kind: zeroloop.Wait},
	}); ok {
		t.Fatal("wait should be skipped")
	}
	tool, ok := chatItemFromEntry(history.Entry{
		Seq: 4, Message: zeroloop.Message{Kind: zeroloop.ToolCall, ToolName: "run_bash", CallID: "c1"},
	})
	if !ok || tool.Role != "tool" || tool.Tool != "run_bash" {
		t.Fatalf("tool: %+v ok=%v", tool, ok)
	}
}
