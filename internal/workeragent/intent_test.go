package workeragent

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/workeragent/jsonstore"
	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

func TestIntentToggleAndSnapshot(t *testing.T) {
	for _, provider := range []string{"chat", "responses"} {
		t.Run(provider, func(t *testing.T) {
			ctx := t.Context()
			var calls atomic.Int32
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := calls.Add(1)
				raw, _ := io.ReadAll(r.Body)
				body := string(raw)
				enabled := n != 3
				for _, name := range []string{"intent_set", "intent_get", "intent_clear"} {
					if strings.Contains(body, name) != enabled {
						t.Errorf("turn %d unexpected %s", n, name)
					}
				}
				if strings.Contains(body, "private-purpose") != (n == 2 || n == 4) {
					t.Errorf("turn %d intent isolation: %s", n, body)
				}
				if strings.Contains(body, "Previously recorded intentions") != (n == 4) {
					t.Errorf("turn %d snapshot: %s", n, body)
				}
				if n == 2 && !strings.Contains(body, `\"path\"`) {
					t.Errorf("no tool path: %s", body)
				}
				if provider == "responses" {
					var wire struct {
						Instructions string
						Input        []struct {
							Role    string
							Content json.RawMessage
						}
						Options struct{ Mode string } `json:"prompt_cache_options"`
					}
					if err := json.Unmarshal(raw, &wire); err != nil || wire.Instructions != "" || wire.Options.Mode != "implicit" || len(wire.Input) == 0 || wire.Input[0].Role != "developer" || !strings.Contains(string(wire.Input[0].Content), "prompt_cache_breakpoint") {
						t.Errorf("missing developer cache block: %s", body)
					}
					markers := 1
					if n >= 3 {
						markers = 2
					}
					if strings.Count(body, "prompt_cache_breakpoint") != markers || strings.Count(body, `"mode":"explicit"`) != markers {
						t.Errorf("turn %d markers: %s", n, body)
					}
				} else if strings.Contains(body, "prompt_cache_") {
					t.Error("cache flags sent to chat")
				}
				if n > 1 {
					w.Header().Set("Content-Type", "application/json")
					if provider == "responses" {
						fmt.Fprintf(w, `{"id":"r%d","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":"done"}]}]}`, n)
					} else {
						fmt.Fprint(w, `{"id":"c","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"done"}}]}`)
					}
					return
				}
				name, args := "intent_set", `{"intent":"Record goal","purpose":"private-purpose","id":null,"parent_id":null,"reason":"remember"}`
				w.Header().Set("Content-Type", "application/json")
				if provider == "responses" {
					fmt.Fprintf(w, `{"id":"r%d","status":"completed","output":[{"type":"function_call","call_id":"turn%d","name":%q,"arguments":%q}]}`, n, n, name, args)
				} else {
					fmt.Fprintf(w, `{"id":"c","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"type":"function","id":"turn%d","function":{"name":%q,"arguments":%q}}]}}]}`, n, name, args)
				}
			}))
			defer srv.Close()
			dir := t.TempDir()
			ca := filepath.Join(dir, "ca.pem")
			if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0600); err != nil {
				t.Fatal(err)
			}
			cfg := Config{StateDir: dir, Provider: provider, BaseURL: srv.URL + "/v1", CAFile: ca, Model: "fixture", Timeout: 2 * time.Second, PromptCacheBreakpoints: provider == "responses"}
			for i, on := range []bool{true, false, true} {
				cfg.IntentEnabled = on
				s, err := Open(ctx, cfg)
				if err != nil {
					t.Fatal(err)
				}
				_, err = s.testMessage(ctx, "ws", "a", "hello", centerpolicy.Subject{})
				if err == nil && i == 0 {
					err = s.eng.ApplyActiveContext(ctx, protocol.AgentRef{WorkspaceID: "ws", AgentID: "a"}, "summary", []history.Seq{2, 3})
				}
				if closeErr := s.Close(ctx); closeErr != nil {
					t.Fatal(closeErr)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if calls.Load() != 4 {
				t.Fatal(calls.Load())
			}
		})
	}
}

func TestIntentHiddenHistory(t *testing.T) {
	st, err := jsonstore.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	ref := protocol.AgentRef{WorkspaceID: "ws", AgentID: "a"}
	if err = st.CreateWorkspace(ctx, ref.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	if err = st.CreateAgent(ctx, ref, checkpoint.Checkpoint{State: checkpoint.Idle}); err != nil {
		t.Fatal(err)
	}
	messages := []protocol.Message{
		{Kind: protocol.UserMessage},
		{Kind: protocol.ToolCall, ToolName: "intent_get", CallID: "secret"},
		{Kind: protocol.ToolCall, ToolName: "read_job", CallID: "other"},
		{Kind: protocol.ToolResult, CallID: "secret"},
		{Kind: protocol.ToolResult, CallID: "other"},
	}
	if _, err = st.Commit(ctx, ref, 1, checkpoint.Checkpoint{State: checkpoint.Idle, HistoryThrough: 5}, messages); err != nil {
		t.Fatal(err)
	}
	hist := modelcontext.Snapshot(st, ref, 5, nil)
	visible, err := intentHistoryView(hist, false).ReadAfter(ctx, 2)
	if err != nil || len(visible) != 2 || visible[0].Seq != 3 || visible[1].Seq != 5 {
		t.Fatal(visible, err)
	}
	original, err := intentHistoryView(hist, true).ReadAfter(ctx, 0)
	if err != nil || len(original) != 5 {
		t.Fatal(original, err)
	}
}
