package openairesponses_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/openairesponses"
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
			raw = `{"id":"second","status":"completed","output":[{"type":"function_call","call_id":"wait_call","name":"wait","arguments":"{}"}]}`
		case 3:
			if len(items) != 2 || items[0].CallID != "" || !strings.Contains(string(items[0].Content), "background_tool_result") ||
				!strings.Contains(string(items[0].Content), callID) || items[1].CallID != "wait_call" {
				t.Fatalf("late result and wait ack have incorrect format: %s", encoded)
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
		Model: "test", WaitToolName: "wait", ContinuationInstruction: "continue", BackgroundReceipts: true,
		Tools: []openairesponses.Tool{{Name: "run_bash", Async: true}, {Name: "wait"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	input := zeroloop.ModelInput{}
	for range 2 {
		output, err := model.Generate(t.Context(), input)
		if err != nil {
			t.Fatal(err)
		}
		input.ModelState = output.ModelState
		input.Messages = append(input.Messages, output.Messages...)
	}
	input.Messages = append(input.Messages, zeroloop.Message{
		Kind: zeroloop.ToolResult, CallID: callID, Payload: json.RawMessage(`{"stdout":"ok"}`),
	})
	if _, err := model.Generate(t.Context(), input); err != nil {
		t.Fatal(err)
	}
}
