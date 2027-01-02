package openairesponses_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/internal/workeragent/modelinput"
	"github.com/akzj/zeroloop/internal/workeragent/openairesponses"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
	"github.com/openai/openai-go/v4/responses"
)

func TestSkillCacheRollingPrefix(t *testing.T) {
	log := &testHistory{messages: []protocol.Message{{Kind: protocol.UserMessage, Payload: json.RawMessage(`"task"`)}}}
	input := modelcontext.Input{History: log, ContextSummary: "summary"}
	var wire []byte
	client := stubClient(func(p responses.ResponseNewParams) (*responses.Response, error) {
		var err error
		wire, err = json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		return &responses.Response{ID: "r", Status: "completed"}, nil
	})
	options := openairesponses.Options{Model: "test", ContinuationInstruction: "continue", Instructions: "base", CacheBreakpoints: true}
	m, err := openairesponses.New(client, options)
	if err != nil {
		t.Fatal(err)
	}
	var previous []any
	check := func(skill string, boundary int) {
		t.Helper()
		ctx := modelinput.WithSkill(t.Context(), modelinput.Skill{Text: skill})
		if _, err := m.Generate(ctx, input); err != nil {
			t.Fatal(err)
		}
		var req struct {
			Options struct{ Mode string } `json:"prompt_cache_options"`
			Input   []json.RawMessage
		}
		if err := json.Unmarshal(wire, &req); err != nil {
			t.Fatal(err)
		}
		if req.Options.Mode != "implicit" || len(req.Input) <= boundary+2 || !strings.Contains(string(req.Input[boundary+1]), skill) {
			t.Fatalf("layout: %s", wire)
		}
		var prefix []any
		for i, item := range req.Input {
			var msg struct {
				Role    string
				Content json.RawMessage
			}
			if err := json.Unmarshal(item, &msg); err != nil {
				t.Fatal(err)
			}
			if msg.Role == "assistant" {
				var blocks []struct{ Type, Text string }
				if err := json.Unmarshal(msg.Content, &blocks); err != nil || len(blocks) != 1 || blocks[0].Type != "output_text" || blocks[0].Text != "done" {
					t.Fatalf("invalid cached assistant block: %s", item)
				}
			} else if strings.Contains(string(item), `"type":"output_text"`) {
				t.Fatalf("unexpected output block: %s", item)
			}
			want := 0
			if i == 0 || i == 1 || i == boundary {
				want = 1
			}
			if strings.Count(string(item), `"prompt_cache_breakpoint":{"mode":"explicit"}`) != want {
				t.Fatalf("item %d: %s", i, item)
			}
			if i > boundary {
				continue
			}
			// Cache annotations are metadata. Everything else in the previous
			// prefix, including content shape, phase and call IDs, must match.
			var v any
			if err := json.Unmarshal([]byte(strings.ReplaceAll(string(item), `,"prompt_cache_breakpoint":{"mode":"explicit"}`, "")), &v); err != nil {
				t.Fatal(err)
			}
			prefix = append(prefix, v)
		}
		if len(prefix) < len(previous) || (len(previous) > 0 && !reflect.DeepEqual(previous, prefix[:len(previous)])) {
			t.Fatalf("prefix changed: %s", wire)
		}
		previous = prefix
	}
	check("skill-1", 1) // only working memory before the skill
	for n, id := range []string{"one", "two"} {
		log.messages = append(log.messages, protocol.Message{Kind: protocol.ToolCall, CallID: id, ToolName: "read", Payload: json.RawMessage("{}")}, protocol.Message{Kind: protocol.ToolResult, CallID: id, Payload: json.RawMessage(`{"result":"value"}`)})
		check("skill-2", 2+2*n)
	}
	log.messages = append(log.messages, protocol.Message{Kind: protocol.AssistantMessage, Phase: protocol.FinalAnswer, Payload: json.RawMessage(`"done"`)}, protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`"follow-up"`)})
	check("skill-3", 7)
	if !strings.Contains(string(wire), `"phase":"final_answer"`) {
		t.Fatal("lost assistant phase")
	}
	log.messages = append(log.messages,
		protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`{"text":"caption","input_images":["https://example.invalid/image"]}`)},
		protocol.Message{Kind: protocol.ExternalEvent, Payload: json.RawMessage(`"new event"`)})
	check("skill-4", 9)
	if _, err := m.Generate(t.Context(), input); err != nil || strings.Count(string(wire), "prompt_cache_breakpoint") != 2 || strings.Contains(string(wire), "skill-") {
		t.Fatal("skill leaked into ordinary request", err)
	}
	options.CacheBreakpoints = false
	m, err = openairesponses.New(client, options)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Generate(modelinput.WithSkill(t.Context(), modelinput.Skill{Text: "skill-off"}), input); err != nil || strings.Contains(string(wire), "prompt_cache_") || !strings.Contains(string(wire), "skill-off") {
		t.Fatal("explicit opt-out ignored", err)
	}
}

// A second user turn is the first time an ordinary conversation moves a
// previous assistant reply into the explicitly cached prefix.
func TestSkillCacheAssistantReplay(t *testing.T) {
	for _, phase := range []string{"commentary", "final_answer"} {
		t.Run(phase, func(t *testing.T) {
			h := &testHistory{messages: []protocol.Message{
				{Kind: protocol.UserMessage, Payload: json.RawMessage(`"First test"`)},
				{Kind: protocol.AssistantMessage, Phase: protocol.FinalAnswer, Payload: json.RawMessage(`"OK"`)},
				{Kind: protocol.UserMessage, Payload: json.RawMessage(`"Reply OK."`)},
			}}
			if phase == "commentary" {
				h.messages[1].Phase = protocol.Commentary
			}
			client := stubClient(func(p responses.ResponseNewParams) (*responses.Response, error) {
				raw, err := json.Marshal(p)
				if err != nil {
					t.Fatal(err)
				}
				var req struct {
					Input []struct {
						Role, Phase string
						Content     json.RawMessage
					}
				}
				if err = json.Unmarshal(raw, &req); err != nil {
					t.Fatal(err)
				}
				if len(req.Input) != 5 || req.Input[2].Role != "assistant" || req.Input[2].Phase != phase || req.Input[3].Role != "developer" || req.Input[4].Role != "user" {
					t.Fatalf("unexpected layout: %s", raw)
				}
				var blocks []struct {
					Type, Text string
					Cache      struct{ Mode string } `json:"prompt_cache_breakpoint"`
				}
				if err = json.Unmarshal(req.Input[2].Content, &blocks); err != nil || len(blocks) != 1 || blocks[0].Type != "output_text" || blocks[0].Text != "OK" || blocks[0].Cache.Mode != "explicit" {
					t.Fatalf("invalid replay: %s", raw)
				}
				return &responses.Response{ID: "r", Status: "completed"}, nil
			})
			m, err := openairesponses.New(client, openairesponses.Options{Model: "test", ContinuationInstruction: "continue", Instructions: "Answer briefly.", CacheBreakpoints: true})
			if err != nil {
				t.Fatal(err)
			}
			ctx := modelinput.WithSkill(t.Context(), modelinput.Skill{Text: "Be concise."})
			if _, err = m.Generate(ctx, modelcontext.Input{History: h}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
