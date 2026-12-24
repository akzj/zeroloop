package chatcompletions_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/internal/workeragent/chatcompletions"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
)

type stubClient func(openai.ChatCompletionNewParams) (*openai.ChatCompletion, error)

func (f stubClient) New(_ context.Context, params openai.ChatCompletionNewParams, _ ...option.RequestOption) (*openai.ChatCompletion, error) {
	return f(params)
}

type testHistory struct {
	messages []protocol.Message
}

func (h *testHistory) Through() history.Seq { return history.Seq(len(h.messages)) }
func (h *testHistory) ReadAfter(_ context.Context, after history.Seq) ([]history.Entry, error) {
	var entries []history.Entry
	for i, message := range h.messages[after:] {
		entries = append(entries, history.Entry{Seq: after + history.Seq(i) + 1, Message: message})
	}
	return entries, nil
}

func TestChatReplaysHistoryWithoutRemoteState(t *testing.T) {
	log := &testHistory{messages: []protocol.Message{
		{Kind: protocol.UserMessage, Payload: json.RawMessage(`"first"`)},
		{Kind: protocol.ToolCall, CallID: "cmd", ToolName: "run_bash", Payload: json.RawMessage(`{}`)},
		{Kind: protocol.Wait, CallID: "wait1", ToolName: "wait", Payload: json.RawMessage(`{}`)},
		{Kind: protocol.ToolResult, CallID: "cmd", Payload: json.RawMessage(`{"stdout":"ok"}`)},
		{Kind: protocol.AssistantMessage, Payload: json.RawMessage(`"answer"`)},
	}}
	client := stubClient(func(params openai.ChatCompletionNewParams) (*openai.ChatCompletion, error) {
		if params.ParallelToolCalls.Value {
			t.Fatal("expected parallel tool calls disabled")
		}
		raw, err := json.Marshal(params.Messages)
		if err != nil {
			t.Fatal(err)
		}
		var items []struct {
			Role       string `json:"role"`
			Content    any    `json:"content"`
			ToolCallID string `json:"tool_call_id"`
			ToolCalls  []struct {
				ID       string `json:"id"`
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tool_calls"`
		}
		if err := json.Unmarshal(raw, &items); err != nil {
			t.Fatal(err)
		}
		var order []string
		for _, item := range items {
			switch item.Role {
			case "system", "developer":
				order = append(order, item.Role)
			case "user":
				order = append(order, "user")
			case "assistant":
				if len(item.ToolCalls) > 0 {
					order = append(order, "assistant:"+item.ToolCalls[0].Function.Name)
				} else {
					order = append(order, "assistant")
				}
			case "tool":
				order = append(order, "tool:"+item.ToolCallID)
			}
		}
		want := []string{"system", "user", "assistant:run_bash", "tool:cmd", "assistant:wait", "user", "tool:wait1", "assistant", "developer"}
		if !reflect.DeepEqual(order, want) {
			t.Fatalf("bad replay order %v from %s", order, raw)
		}
		if rawContent(items[len(items)-1].Content) != "probe host continuation" {
			t.Fatalf("recovery cue was not sent after the assistant draft as developer guidance: %s", raw)
		}
		if !strings.Contains(rawContent(items[5].Content), "background_tool_result") {
			t.Fatalf("expected background result event: %s", raw)
		}
		return &openai.ChatCompletion{Choices: []openai.ChatCompletionChoice{{
			Message: openai.ChatCompletionMessage{
				Role:    "assistant",
				Content: "done",
			},
		}}}, nil
	})
	model, err := chatcompletions.New(client, chatcompletions.Options{
		Model: "deepseek-chat", WaitToolName: "wait", ContinuationInstruction: "probe host continuation",
		Tools: []chatcompletions.Tool{{Name: "run_bash", Async: true}, {Name: "wait"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	output, err := model.Generate(t.Context(), modelcontext.Input{History: log})
	if err != nil {
		t.Fatal(err)
	}
	if len(output.ModelState) != 0 || len(output.Messages) != 1 || output.Messages[0].Kind != protocol.AssistantMessage {
		t.Fatalf("unexpected output: %+v", output)
	}
}

func TestChatReplaysFromContextSummary(t *testing.T) {
	log := &testHistory{messages: []protocol.Message{
		{Kind: protocol.UserMessage, Payload: json.RawMessage(`"kept"`)},
	}}
	client := stubClient(func(params openai.ChatCompletionNewParams) (*openai.ChatCompletion, error) {
		raw, _ := json.Marshal(params.Messages)
		body := string(raw)
		if !strings.Contains(body, "historical notes, not a new user request or approval") ||
			!strings.Contains(body, "kept") || strings.Contains(body, `"old"`) || strings.Contains(body, "probe host continuation") {
			t.Fatalf("messages=%s", body)
		}
		return &openai.ChatCompletion{Choices: []openai.ChatCompletionChoice{{
			Message: openai.ChatCompletionMessage{Content: "ok"},
		}}}, nil
	})
	model, err := chatcompletions.New(client, chatcompletions.Options{
		Model: "deepseek-chat", WaitToolName: "wait", ContinuationInstruction: "probe host continuation",
		Tools: []chatcompletions.Tool{{Name: "wait"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = model.Generate(t.Context(), modelcontext.Input{
		History: log, ContextSummary: "prior notes",
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestChatDecodesToolCallAndWait(t *testing.T) {
	client := stubClient(func(openai.ChatCompletionNewParams) (*openai.ChatCompletion, error) {
		raw := `{"usage":{"prompt_tokens":1200,"completion_tokens":20,"total_tokens":1220,"prompt_cache_hit_tokens":512},"choices":[{"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"id":"w1","type":"function","function":{"name":"wait","arguments":"{}"}}]}}]}`
		var completion openai.ChatCompletion
		if err := json.Unmarshal([]byte(raw), &completion); err != nil {
			t.Fatal(err)
		}
		return &completion, nil
	})
	model, err := chatcompletions.New(client, chatcompletions.Options{
		Model: "deepseek-chat", WaitToolName: "wait", ContinuationInstruction: "continue",
		Tools: []chatcompletions.Tool{{Name: "wait"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	output, err := model.Generate(t.Context(), modelcontext.Input{History: &testHistory{}})
	if err != nil {
		t.Fatal(err)
	}
	if len(output.Messages) != 1 || output.Messages[0].Kind != protocol.Wait || output.Messages[0].CallID != "w1" {
		t.Fatalf("unexpected output: %+v", output)
	}
	if u := output.Usage; u == nil || u.TotalTokens != 1220 || u.CachedTokens == nil || *u.CachedTokens != 512 {
		t.Fatalf("usage = %+v", u)
	}

	if len(output.Exchange.Request) == 0 || len(output.Exchange.Response) == 0 {
		t.Fatalf("expected exchange payloads, got %+v", output.Exchange)
	}
}

func rawContent(content any) string {
	switch v := content.(type) {
	case string:
		return v
	default:
		raw, _ := json.Marshal(v)
		return string(raw)
	}
}
