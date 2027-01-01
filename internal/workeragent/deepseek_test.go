package workeragent

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

func TestLiveDeepSeek(t *testing.T) {
	if os.Getenv("ZEROLOOP_DEEPSEEK_EVAL") != "1" {
		t.Skip("paid synthetic evaluation disabled")
	}
	cfg := deepSeekLiveConfig()
	model, _, closeModel, err := directModel(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeModel()
	in := compactFixture()
	h := in.History.(imageTestHistory)
	h[0].Payload = json.RawMessage(`"只调用一次 list_executors，不执行其他工具。然后仅回复在线的机器 ID。"`)
	for i := 0; i < 2; i++ {
		in.History = h
		out, err := model.Generate(t.Context(), in)
		if err != nil {
			t.Fatal(classifyModelError(err).code)
		}
		if out.Usage == nil || out.Usage.TotalTokens == 0 {
			t.Fatal("missing usage")
		}
		t.Logf("turn=%d tokens=%d", i+1, out.Usage.TotalTokens)
		in.ModelState = out.ModelState
		calls := 0
		for _, m := range out.Messages {
			h = append(h, history.Entry{Seq: h.Through() + 1, Message: m})
			if m.Kind == protocol.ToolCall {
				if i != 0 || m.ToolName != "list_executors" {
					t.Fatal("unexpected tool")
				}
				calls++
				h = append(h, history.Entry{Seq: h.Through() + 1, Message: protocol.Message{Kind: protocol.ToolResult, CallID: m.CallID, Payload: json.RawMessage(`{"executors":[{"id":"fixture-731","online":true}]}`)}})
			}
		}
		if i == 0 && calls != 1 || i == 1 && (!out.EndsTurn() || !strings.Contains(string(out.Messages[len(out.Messages)-1].Payload), "fixture-731")) {
			t.Fatal("failed simulated tool workflow")
		}
	}
}

func TestDeepSeekProfile(t *testing.T) {
	var count atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req dsRequest
		if r.URL.Path != "/v1/messages" || r.Header.Get("anthropic-version") != "2023-06-01" || json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Messages) == 0 || req.System == "" {
			t.Error("bad Messages request")
			http.Error(w, "bad", 400)
			return
		}
		n := count.Add(1)
		if r.Header.Get("x-deepseek-harness-user-id") == "" || r.Header.Get("x-deepseek-harness-session-id") == "" || (r.Header.Get("x-deepseek-harness-compact") == "1") != (n > 2) {
			t.Error("missing or incorrect harness headers")
		}
		if n <= 2 {
			if !req.Stream || req.Output["effort"] != "high" || req.Thinking["type"] != "enabled" || req.MaxTokens != 32768 || len(req.Tools) < 3 {
				t.Error("bad DSH profile")
			}
			w.Header().Set("Content-Type", "text/event-stream")
			send := func(v string) { fmt.Fprintf(w, "data: %s\n\n", v) }
			send(`{"type":"message_start","message":{"usage":{"input_tokens":9,"cache_read_input_tokens":3}}}`)
			if n == 1 {
				send(`{"type":"content_block_start","index":0,"content_block":{"type":"thinking"}}`)
				send(`{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"private-marker"}}`)
				send(`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"signed"}}`)
				send(`{"type":"content_block_stop","index":0}`)
				send(`{"type":"content_block_start","index":1,"content_block":{"type":"text","text":"checking"}}`)
				send(`{"type":"content_block_stop","index":1}`)
				send(`{"type":"content_block_start","index":2,"content_block":{"type":"tool_use","name":"list_executors","id":"a","input":{"intent":"Check access"}}}`)
				send(`{"type":"content_block_stop","index":2}`)
				send(`{"type":"content_block_start","index":3,"content_block":{"type":"tool_use","name":"read","id":"b","input":{}}}`)
				for _, part := range []string{`{"executor_id":"dev",`, `"intent":"Check code","file_path":"one"}`} {
					send(fmt.Sprintf(`{"type":"content_block_delta","index":3,"delta":{"type":"input_json_delta","partial_json":%q}}`, part))
				}
				send(`{"type":"content_block_stop","index":3}`)
				send(`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":10}}`)
			} else {
				m := req.Messages
				if len(m) != 3 || len(m[1].Content) != 4 || m[1].Content[0].Thinking != "private-marker" || m[1].Content[0].Signature != "signed" || m[1].Content[3].Name != "read" || len(m[2].Content) != 3 || m[2].Content[0].ToolUseID != "a" || m[2].Content[1].ToolUseID != "b" || m[2].Content[2].Text != "new" {
					t.Error("lost native blocks or interleaved user input")
				}
				send(`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"done"}}`)
				send(`{"type":"content_block_stop","index":0}`)
				send(`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`)
			}
			send(`{"type":"message_stop"}`)
			return
		}
		if req.Stream || len(req.Tools) > 0 || req.Thinking["type"] != "disabled" || req.Output != nil {
			t.Error("invalid compact request")
		}
		text := intentReply
		if n >= 4 {
			text = selectionReply
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"stop_reason":"end_turn","content":[{"type":"text","text":%q}]}`, text)
	}))
	defer srv.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Profile: DeepSeekProfile, Provider: "messages", Model: "deepseek-v4-flash", BaseURL: srv.URL + "/v1/", CAFile: ca, Timeout: time.Minute, Previews: &PreviewChannel{}, ToolHTTP: &http.Client{}, Jobs: &JobClient{}, IntentEnabled: true, AutoCompactLimit: 10}
	model, hook, closeModel, err := directModel(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer closeModel()
	in := compactFixture()
	out, err := model.Generate(t.Context(), in)
	if err != nil || len(out.Messages) != 3 || out.Messages[0].Phase != protocol.Commentary || out.EndsTurn() || out.Usage == nil || out.Usage.TotalTokens != 22 || len(out.Exchange.Response) != 0 || !strings.Contains(string(out.ModelState), "private-marker") {
		t.Fatalf("first response: %v", err)
	}
	h := in.History.(imageTestHistory)
	add := func(m protocol.Message) { h = append(h, history.Entry{Seq: h.Through() + 1, Message: m}) }
	for _, m := range out.Messages {
		if strings.Contains(string(m.Payload), "private-marker") {
			t.Fatal("reasoning leaked")
		}
		add(m)
	}
	add(protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`"new"`)})
	for _, id := range []string{"b", "a"} {
		v := "1"
		if id == "b" {
			v = "2"
		}
		add(protocol.Message{Kind: protocol.ToolResult, CallID: id, Payload: json.RawMessage(v)})
	}
	in.History = h
	in.ModelState = out.ModelState
	out, err = model.Generate(t.Context(), in)
	if err != nil || !out.EndsTurn() || strings.Contains(string(out.Exchange.Request), "private-marker") {
		t.Fatalf("final response: %v", err)
	}
	if strings.Contains(string(projectDeepSeekState(out.ModelState, history.Ranges{{First: 1, Last: 1}})), "private-marker") {
		t.Fatal("removed turn retained")
	}
	applied := false
	fixture := compactFixture()
	fixture.History = append(fixture.History.(imageTestHistory), history.Entry{Seq: 2, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`"latest"`)}})
	hook(t.Context(), fixture, &modelcontext.Usage{TotalTokens: 212499}, func(summary string, remove []history.Seq) error {
		applied = summary == "saved" && len(remove) == 1
		return nil
	})
	if !applied || count.Load() != 4 {
		t.Fatal("compaction failed")
	}
}

func TestDeepSeekRejectPartialStream(t *testing.T) {
	const start = "data: {\"type\":\"message_start\"}\n\n"
	for _, raw := range []string{
		start + "data: [DONE]\n\n",
		start + "data: {\"type\":\"message_stop\"}\n\n",
		start + `data: {"type":"content_block_start","index":0,"content_block":{"type":"tool_use","input":{}}}

data: {"type":"content_block_stop","index":0}

data: {"type":"message_delta","delta":{"stop_reason":"tool_use"}}

`,
	} {
		if b, err := readModelStream(t.Context(), strings.NewReader(raw), nil, nil, &dsStream{}); err == nil || b != nil {
			t.Fatal("incomplete stream accepted")
		}
	}
}

func deepSeekLiveConfig() Config {
	return Config{Profile: DeepSeekProfile, Provider: "messages", Model: "deepseek-v4-flash", BaseURL: os.Getenv("ZEROLOOP_EVAL_BASE_URL"), APIKeyEnv: "ZEROLOOP_EVAL_API_KEY", Timeout: time.Minute, Previews: &PreviewChannel{}, ToolHTTP: &http.Client{}, Jobs: &JobClient{}, IntentEnabled: true}
}

func TestDeepSeekToolMapping(t *testing.T) {
	for _, tc := range []struct{ name, raw, tool, expected string }{
		{"bash", `{"executor_id":"dev","command":"test","intent":"test","description":"legacy","yieldMs":0}`, "exec_command", `{"executor_id":"dev","shell":"test","intent":"test","yield_ms":0}`},
		{"bash", `{"executor_id":"dev","command":"printf ok","description":"test","timeoutMs":1001}`, "exec_command", `{"executor_id":"dev","shell":"printf ok","intent":"test","timeout_sec":2}`},
		{"read", `{"intent":"核对实现","executor_id":"dev","file_path":"a","offset":5,"limit":2}`, "read_file", `{"executor_id":"dev","ranges":[{"path":"a","start_line":5,"end_line":6}],"intent":"核对实现"}`},
		{"edit", `{"intent":"修复错误","executor_id":"dev","file_path":"a","old_string":"a","new_string":"b","version":"v"}`, "edit_file", `{"executor_id":"dev","path":"a","edits":[{"old_text":"a","new_text":"b"}],"version":"v","intent":"修复错误"}`},
		{"job_output", `{"intent":"查看日志","executor_id":"dev","job_id":"original","wait":true}`, "read_job", `{"intent":"查看日志","executor_id":"dev","job_id":"original","size":8192,"timeout_sec":5}`},
		{"send_message", `{"intent":"同步进度","agent":"agent","message":"hello"}`, "send_to", `{"intent":"同步进度","id":"agent","message":"hello"}`},
	} {
		name, payload, err := dsToolInput(tc.name, []byte(tc.raw))
		var want, got any
		if err != nil || name != tc.tool || json.Unmarshal(payload, &got) != nil || json.Unmarshal([]byte(tc.expected), &want) != nil || !reflect.DeepEqual(want, got) {
			t.Errorf("%s: %s %s %v", tc.name, name, payload, err)
		}
	}
}
func TestDeepSeekPartialProjection(t *testing.T) {
	s := dsState{Model: "flash", Turns: []dsTurn{{First: 1, Last: 2, Private: map[int][]dsBlock{0: {{Type: "thinking", Thinking: "private-marker"}}}, Native: map[int]dsBlock{0: {Name: "bash"}, 1: {Name: "read"}}}}}
	raw, _ := json.Marshal(s)
	projected := string(projectDeepSeekState(raw, history.Ranges{{First: 2, Last: 3}}))
	if strings.Contains(projected, "private-marker") || strings.Contains(projected, "bash") || !strings.Contains(projected, "read") {
		t.Fatal("incorrect partial projection")
	}
}

func TestFlashProjectionDropsOldPrivateStateAcrossTurns(t *testing.T) {
	s := dsState{Model: "flash", Turns: []dsTurn{{First: 1, Last: 1}, {First: 3, Last: 3, Private: map[int][]dsBlock{0: {{Type: "thinking", Thinking: "private-marker"}}}, Native: map[int]dsBlock{0: {Name: "read"}}}}}
	raw, _ := json.Marshal(s)
	after := string(projectDeepSeekState(raw, history.Ranges{{First: 2, Last: 3}}))
	if strings.Contains(after, "private-marker") || !strings.Contains(after, "read") {
		t.Fatal("invalid context projection")
	}
}

func TestDeepSeekPriorImages(t *testing.T) {
	m := dsModel{images: true, budget: dsImageBudget{count: 1, bytes: 3}}
	entries := []history.Entry{
		{Seq: 1, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`{"text":"prior","input_images":["data:image/png;base64,YWJj"]}`)}},
		{Seq: 2, Message: protocol.Message{Kind: protocol.ToolResult, Payload: json.RawMessage(`{"text":"latest","input_images":["data:image/png;base64,ZGVm"]}`)}},
	}
	if _, err := m.projectImages(entries, 0); err == nil {
		t.Fatal("new images silently omitted")
	}
	blocks, err := m.projectImages(entries, 1)
	if err != nil || len(blocks[1]) != 1 || !strings.Contains(blocks[1][0].Text, "prior") || len(blocks[2]) != 2 || blocks[2][1].Source.Data != "ZGVm" {
		t.Fatal("wrong image projection")
	}
	if !strings.Contains(string(entries[0].Payload), "YWJj") {
		t.Fatal("history changed")
	}
}

func TestDeepSeekHarnessDefaults(t *testing.T) {
	c := Config{Model: "deepseek-flash", Provider: "messages", Profile: DeepSeekProfile, BaseURL: "https://example.test/anthropic", IdleTimeout: time.Minute}
	model, _, closeModel, err := directModel(c)
	if err != nil {
		t.Fatal(err)
	}
	defer closeModel()
	m := model.(conversationModel).Model.(*dsModel)
	if !m.images || m.request.MaxTokens != 256000 || m.endpoint != "https://example.test/anthropic/v1/messages" {
		t.Fatal("incorrect Flash defaults")
	}
	headers := func(agent string) http.Header {
		h := http.Header{}
		m.harnessHeaders(h, protocol.AgentRef{WorkspaceID: "private-workspace", AgentID: protocol.AgentID(agent)}, false)
		return h
	}
	a, b := headers("a"), headers("b")
	if a.Get("x-deepseek-harness-user-id") == "" || a.Get("x-deepseek-harness-user-id") != b.Get("x-deepseek-harness-user-id") || a.Get("x-deepseek-harness-session-id") == b.Get("x-deepseek-harness-session-id") || !reflect.DeepEqual(a, headers("a")) || strings.Contains(fmt.Sprint(a), "private-workspace") {
		t.Fatal("unexpected harness scope")
	}
	in := compactFixture()
	in.History = imageTestHistory{
		{Seq: 1, Message: protocol.Message{Kind: protocol.ToolCall, CallID: "tool", ToolName: "read", Payload: json.RawMessage(`{}`)}},
		{Seq: 2, Message: protocol.Message{Kind: protocol.ToolResult, CallID: "tool", Payload: json.RawMessage(`{"text":"caption","input_images":["data:image/png;base64,YWJj"]}`)}},
	}
	messages, _, err := m.replay(t.Context(), in, true)
	if err != nil || len(messages) != 2 || len(messages[1].Content) != 1 {
		t.Fatal("tool replay", err)
	}
	block := messages[1].Content[0]
	if block.Type != "tool_result" || len(block.Content) != 2 || block.Content[1].Type != "image" || block.Content[0].Text != "caption" {
		t.Fatal("missing tool image")
	}
}
