package openairesponses_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/internal/workeragent/modelinput"
	"github.com/akzj/zeroloop/internal/workeragent/openairesponses"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/responses"
)

type stubClient func(responses.ResponseNewParams) (*responses.Response, error)

func (f stubClient) New(_ context.Context, params responses.ResponseNewParams, _ ...option.RequestOption) (*responses.Response, error) {
	return f(params)
}

func TestSynchronousGatewayCanAcknowledgeBackgroundWork(t *testing.T) {
	const callID = "bash_call"
	step := 0
	client := stubClient(func(params responses.ResponseNewParams) (*responses.Response, error) {
		step++
		encoded, err := json.Marshal(params.Input)
		if err != nil {
			t.Fatal(err)
		}
		var items []struct {
			CallID  string          `json:"call_id"`
			Output  string          `json:"output"`
			Content json.RawMessage `json:"content"`
		}
		if err := json.Unmarshal(encoded, &items); err != nil {
			t.Fatal(err)
		}

		var raw string
		switch step {
		case 1:
			raw = `{"id":"first","status":"completed","output":[{"type":"function_call","call_id":"bash_call","name":"run_bash","arguments":"{}"}]}`
		case 2:
			if len(items) != 1 || items[0].CallID != callID || !strings.Contains(items[0].Output, `"status":"pending"`) {
				t.Fatalf("gateway did not receive the immediate receipt: %s", encoded)
			}
			raw = `{"id":"second","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Submitted"}]}]}`
		case 3:
			if len(items) != 1 || items[0].CallID != "" || !strings.Contains(string(items[0].Content), "background_tool_result") ||
				!strings.Contains(string(items[0].Content), callID) {
				t.Fatalf("late result has incorrect format: %s", encoded)
			}
			raw = `{"id":"third","status":"completed","output":[]}`
		default:
			t.Fatal("unexpected model call")
		}
		var response responses.Response
		if err := json.Unmarshal([]byte(raw), &response); err != nil {
			t.Fatal(err)
		}
		return &response, nil
	})
	model, err := openairesponses.New(client, openairesponses.Options{
		RemoteStoreResponses: true, Model: "test", ContinuationInstruction: "continue", BackgroundReceipts: true,
		Tools: []openairesponses.Tool{{Name: "run_bash", Async: true}},
	})
	if err != nil {
		t.Fatal(err)
	}
	log := &testHistory{}
	input := modelcontext.Input{History: log}
	for range 2 {
		output, err := model.Generate(t.Context(), input)
		if err != nil {
			t.Fatal(err)
		}
		input.ModelState = output.ModelState
		log.messages = append(log.messages, output.Messages...)
	}
	log.messages = append(log.messages, protocol.Message{
		Kind: protocol.ToolResult, CallID: callID, Payload: json.RawMessage(`{"stdout":"ok"}`),
	})
	if _, err := model.Generate(t.Context(), input); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(log.reads, []history.Seq{0, 1, 2}) {
		t.Fatalf("unexpected read cursors: %v", log.reads)
	}
}

type testHistory struct {
	messages []protocol.Message
	reads    []history.Seq
}

func (h *testHistory) Through() history.Seq { return history.Seq(len(h.messages)) }
func (h *testHistory) ReadAfter(_ context.Context, after history.Seq) ([]history.Entry, error) {
	h.reads = append(h.reads, after)
	var entries []history.Entry
	for i, message := range h.messages[after:] {
		entries = append(entries, history.Entry{Seq: after + history.Seq(i) + 1, Message: message})
	}
	return entries, nil
}

func TestLocalReplayWithoutRemoteStore(t *testing.T) {
	log := &testHistory{messages: []protocol.Message{
		{Kind: protocol.UserMessage, Payload: json.RawMessage(`"first"`)},
		{Kind: protocol.ToolCall, CallID: "cmd", ToolName: "run_bash", Payload: json.RawMessage(`{}`)},
		{Kind: protocol.LegacyWait, CallID: "wait1", ToolName: "wait", Payload: json.RawMessage(`{}`)},
		{Kind: protocol.ToolResult, CallID: "cmd", Payload: json.RawMessage(`{"stdout":"ok"}`)},
		{Kind: protocol.AssistantMessage, Payload: json.RawMessage(`"answer"`)},
	}}
	client := stubClient(func(params responses.ResponseNewParams) (*responses.Response, error) {
		if !params.Store.Valid() || params.Store.Value || params.PreviousResponseID.Valid() {
			t.Fatalf("unexpected remote state: %+v", params)
		}
		if len(params.Include) != 1 || params.Include[0] != responses.ResponseIncludableReasoningEncryptedContent {
			t.Fatalf("expected encrypted reasoning include, got %#v", params.Include)
		}
		raw, err := json.Marshal(params.Input)
		if err != nil {
			t.Fatal(err)
		}
		var items []struct {
			Type, Role string
			CallID     string `json:"call_id"`
			Content    json.RawMessage
		}
		if err := json.Unmarshal(raw, &items); err != nil {
			t.Fatal(err)
		}
		var order []string
		for _, item := range items {
			kind := item.Type
			if kind == "" && item.Role != "" {
				kind = "message"
			}
			order = append(order, kind+":"+item.Role+":"+item.CallID)
		}
		want := []string{"message:user:", "function_call::cmd", "function_call_output::cmd", "function_call::wait1", "message:user:", "function_call_output::wait1", "message:assistant:", "message:developer:"}
		if !reflect.DeepEqual(order, want) || !strings.Contains(string(items[4].Content), "background_tool_result") {
			t.Fatalf("bad replay: %s", raw)
		}
		return &responses.Response{ID: "new", Status: "completed"}, nil
	})
	model, err := openairesponses.New(client, openairesponses.Options{Model: "test", ContinuationInstruction: "continue", Tools: []openairesponses.Tool{{Name: "run_bash", Async: true}}})
	if err != nil {
		t.Fatal(err)
	}
	output, err := model.Generate(t.Context(), modelcontext.Input{History: log, ModelState: json.RawMessage(`{"response_id":"old","cursor":5}`)})
	if err != nil {
		t.Fatal(err)
	}
	if len(output.ModelState) != 0 || !reflect.DeepEqual(log.reads, []history.Seq{0}) {
		t.Fatalf("output=%+v reads=%v", output, log.reads)
	}
}

func TestLocalReplayPersistsEncryptedReasoning(t *testing.T) {
	step := 0
	client := stubClient(func(params responses.ResponseNewParams) (*responses.Response, error) {
		step++
		raw, err := json.Marshal(params.Input)
		if err != nil {
			t.Fatal(err)
		}
		switch step {
		case 1:
			if params.Store.Value || params.PreviousResponseID.Valid() {
				t.Fatalf("unexpected remote chain: %+v", params)
			}
			return unmarshalOutput(t,
				`{"id":"r1","status":"completed","output":[{"type":"reasoning","id":"rsn","summary":[],"encrypted_content":"cipher"},{"type":"message","id":"m1","role":"assistant","content":[{"type":"output_text","text":"hi"}],"status":"completed"}]}`)
		case 2:
			var items []struct {
				Type             string `json:"type"`
				EncryptedContent string `json:"encrypted_content"`
				Role             string `json:"role"`
			}
			if err := json.Unmarshal(raw, &items); err != nil {
				t.Fatal(err)
			}
			if len(items) < 3 || items[0].Role != "user" || items[1].Type != "reasoning" ||
				items[1].EncryptedContent != "cipher" || items[2].Role != "assistant" {
				t.Fatalf("reasoning was not replayed: %s", raw)
			}
			return unmarshalOutput(t, `{"id":"r2","status":"completed","output":[]}`)
		default:
			t.Fatal("unexpected call")
			return nil, nil
		}
	})
	model, err := openairesponses.New(client, openairesponses.Options{
		Model: "test", ContinuationInstruction: "continue",
	})
	if err != nil {
		t.Fatal(err)
	}
	log := &testHistory{messages: []protocol.Message{{Kind: protocol.UserMessage, Payload: json.RawMessage(`"q"`)}}}
	first, err := model.Generate(t.Context(), modelcontext.Input{History: log})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.ModelState) == 0 || len(first.Messages) != 1 {
		t.Fatalf("expected reasoning state and assistant message: %+v", first)
	}
	log.messages = append(log.messages, first.Messages...)
	if _, err := model.Generate(t.Context(), modelcontext.Input{History: log, ModelState: first.ModelState}); err != nil {
		t.Fatal(err)
	}
}

func TestLocalReplayRejectsReasoningWithoutEncryptedContent(t *testing.T) {
	client := stubClient(func(responses.ResponseNewParams) (*responses.Response, error) {
		return unmarshalOutput(t, `{"id":"r1","status":"completed","output":[{"type":"reasoning","id":"rsn","summary":[]}]}`)
	})
	model, err := openairesponses.New(client, openairesponses.Options{
		Model: "test", ContinuationInstruction: "continue",
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = model.Generate(t.Context(), modelcontext.Input{History: &testHistory{}})
	if err == nil || !strings.Contains(err.Error(), "encrypted_content") {
		t.Fatalf("got %v", err)
	}
}

func TestResponsesReplaysSummaryWithoutRawHistory(t *testing.T) {
	for _, remote := range []bool{false, true} {
		log := &testHistory{}
		client := stubClient(func(params responses.ResponseNewParams) (*responses.Response, error) {
			raw, err := json.Marshal(params.Input)
			if err != nil {
				t.Fatal(err)
			}
			body := string(raw)
			if params.PreviousResponseID.Valid() || !strings.Contains(body, "summarized task") ||
				!strings.Contains(body, "resume from memory") || strings.Contains(body, "original text") {
				t.Fatalf("remote=%t: wrong summary-only replay: %s", remote, body)
			}
			return unmarshalOutput(t, `{"id":"r1","status":"completed","output":[]}`)
		})
		model, err := openairesponses.New(client, openairesponses.Options{
			Model: "test", ContinuationInstruction: "resume from memory",
			RemoteStoreResponses: remote,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := model.Generate(t.Context(), modelcontext.Input{
			History: log, ContextSummary: "summarized task",
		}); err != nil {
			t.Fatal(err)
		}
	}
}

func unmarshalOutput(t *testing.T, raw string) (*responses.Response, error) {
	t.Helper()
	var response responses.Response
	if err := json.Unmarshal([]byte(raw), &response); err != nil {
		t.Fatal(err)
	}
	return &response, nil
}

func TestTailSkillDoesNotAccumulateOrSplitCalls(t *testing.T) {
	log := &testHistory{messages: []protocol.Message{
		{Kind: protocol.UserMessage, Payload: json.RawMessage(`"request"`)},
		{Kind: protocol.ToolCall, CallID: "a", ToolName: "read", Payload: json.RawMessage("{}")},
		{Kind: protocol.ToolResult, CallID: "a", Payload: json.RawMessage("{}")},
		{Kind: protocol.ToolCall, CallID: "b", ToolName: "read", Payload: json.RawMessage("{}")},
		{Kind: protocol.ToolCall, CallID: "c", ToolName: "read", Payload: json.RawMessage("{}")},
		{Kind: protocol.ToolResult, CallID: "c", Payload: json.RawMessage("{}")},
		{Kind: protocol.ToolResult, CallID: "b", Payload: json.RawMessage("{}")},
	}}
	active := true
	client := stubClient(func(params responses.ResponseNewParams) (*responses.Response, error) {
		raw, _ := json.Marshal(params.Input)
		if active {
			if len(params.Tools) != 2 || len(params.Input.OfInputItemList) != 8 || params.Input.OfInputItemList[3].OfMessage == nil || strings.Count(string(raw), "skill-test") != 1 {
				t.Fatalf("missing or misplaced skill: %s", raw)
			}
		} else if len(params.Tools) != 1 || strings.Contains(string(raw), "skill-test") {
			t.Fatal("leaked team context")
		}
		return &responses.Response{ID: "r", Status: "completed"}, nil
	})
	m, err := openairesponses.New(client, openairesponses.Options{Model: "test", ContinuationInstruction: "continue", Tools: []openairesponses.Tool{{Name: "read"}, {Name: "spawn_agent"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, on := range []bool{true, false, true} {
		active = on
		ctx := t.Context()
		if on {
			ctx = modelinput.WithSkill(ctx, modelinput.Skill{Text: "skill-test", CanDelegate: true})
		}
		if _, err = m.Generate(ctx, modelcontext.Input{History: log}); err != nil {
			t.Fatal(err)
		}
	}
}
