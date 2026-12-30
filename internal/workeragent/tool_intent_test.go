package workeragent

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/workeragent/intent"
	"github.com/akzj/zeroloop/pkg/engine"
)

func TestAllToolsRequireOperationIntent(t *testing.T) {
	cfg := Config{ToolHTTP: http.DefaultClient, Jobs: &JobClient{}, IntentEnabled: true}
	check := func(name string, schema map[string]any) {
		t.Helper()
		props := schema["properties"].(map[string]any)
		required := schema["required"].([]string)
		field, ok := props["intent"].(map[string]string)
		if !ok || field["type"] != "string" || field["description"] == "" || !slices.Contains(required, "intent") || props["description"] != nil {
			t.Errorf("%s has invalid intent schema", name)
		}
		for _, key := range []string{"edits", "ranges"} {
			if arr, ok := props[key].(map[string]any); ok {
				if arr["items"].(map[string]any)["properties"].(map[string]any)["intent"] != nil {
					t.Errorf("%s: nested intent", name)
				}
			}
		}
	}
	for _, tool := range agentToolDefinitions(cfg) {
		check(tool.name, tool.schema)
	}
	for _, tool := range dsTools(cfg) {
		check(tool.Name, tool.Schema)
	}
	for _, enabled := range []bool{true, false} {
		cfg.IntentEnabled = enabled
		for _, tool := range dsTools(cfg) {
			name, raw, err := dsToolInput(tool.Name, []byte(`{"intent":" 核对任务状态 "}`))
			if err != nil {
				t.Fatal(err)
			}
			call := summarizeToolCall(engine.Delivery{Message: engine.Message{ToolName: name, Payload: raw}})
			if call.Intent != "核对任务状态" || !enabled && intent.IsTool(name) {
				t.Errorf("%s: %+v", tool.Name, call)
			}
		}
	}
}

func TestInvalidOperationIntent(t *testing.T) {
	for _, v := range []string{"", "  ", "a\nb", strings.Repeat("测", centerprotocol.MaxExecIntentChars+1)} {
		raw, _ := json.Marshal(map[string]string{"intent": v})
		for _, name := range []string{"read_file", "edit_file", "exec_command", "send_to", "jobs", "read_job", "query_job_output", "cancel_job", "list_executors"} {
			d := engine.Delivery{Message: engine.Message{ToolName: name, Payload: raw}}
			if _, err := (agentTools{}).runTool(t.Context(), engine.AgentRef{}, d); !errors.Is(err, errToolInput) || summarizeToolCall(d).Intent != "" {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if _, _, err := (intent.State{}).Apply(intent.Get, "1", raw); err == nil {
			t.Error("invalid private tool explanation")
		}
	}
	guard := guardedModel{}
	for _, raw := range []string{`{}`, `{"intent":"a\nb"}`, `{"intent":"ok","extra":true}`, `{"intent":"等待构建完成后再核对结果"}`} {
		err := guard.validate(engine.ModelOutput{Messages: []engine.Message{{Kind: engine.Wait, ToolName: "wait", Payload: []byte(raw)}}})
		if (err == nil) != strings.Contains(raw, "等待") {
			t.Errorf("wait %s: %v", raw, err)
		}
	}
}
