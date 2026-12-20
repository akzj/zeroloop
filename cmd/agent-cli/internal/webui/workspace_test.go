package webui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/cmd/agent-cli/internal/apphost"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

func TestEmptyWorkspaceOverWebSocket(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dir := t.TempDir()
	config := filepath.Join(dir, "config.yaml")
	t.Setenv("ZEROLOOP_WORKSPACE_TEST_KEY", "unused")
	if err := os.WriteFile(config, []byte(`default_llm: test
llms:
  - id: test
    provider: chat
    model: fixture
    base_url: https://127.0.0.1:1
    api_key_env: ZEROLOOP_WORKSPACE_TEST_KEY
`), 0600); err != nil {
		t.Fatal(err)
	}

	type snapshot struct {
		Session struct {
			WorkspaceID string                  `json:"workspace_id"`
			ActiveAgent string                  `json:"active_agent"`
			Workspaces  []apphost.WorkspaceCard `json:"workspaces"`
		} `json:"session"`
		Agents  []apphost.AgentCard   `json:"agents"`
		History []apphost.HistoryItem `json:"history"`
		LLMs    []json.RawMessage     `json:"llms"`
		Status  json.RawMessage       `json:"status"`
	}
	check := func(raw json.RawMessage, workspace, agent string) {
		t.Helper()
		var snap snapshot
		if err := json.Unmarshal(raw, &snap); err != nil {
			t.Fatal(err)
		}
		want := 0
		if agent != "" {
			want = 1
		}
		if snap.Session.WorkspaceID != workspace || snap.Session.ActiveAgent != agent || len(snap.Agents) != want || len(snap.LLMs) == 0 {
			t.Fatalf("unexpected snapshot for %s/%s: %s", workspace, agent, raw)
		}
		if agent == "" && (snap.Agents == nil || snap.History == nil || len(snap.History) != 0 || string(snap.Status) != "null") {
			t.Fatalf("empty Workspace exposed agent state: %s", raw)
		}
		for _, card := range snap.Session.Workspaces {
			if string(card.ID) == workspace && card.AgentCount == want {
				return
			}
		}
		t.Fatalf("missing Workspace or wrong Agent count: %s", raw)
	}

	withServer := func(workspace, agent string, test func(func(string, string, bool) json.RawMessage)) {
		t.Helper()
		app, err := apphost.Open(ctx, apphost.Options{Dir: dir, ConfigPath: config})
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if err := app.Close(ctx); err != nil {
				t.Error(err)
			}
		}()
		server := httptest.NewServer(http.HandlerFunc(New(app, Options{}).serveWS))
		defer server.Close()
		conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.CloseNow()
		var initial struct {
			Event   string          `json:"event"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := wsjson.Read(ctx, conn, &initial); err != nil || initial.Event != "snapshot" {
			t.Fatalf("initial snapshot: %+v, %v", initial, err)
		}
		check(initial.Payload, workspace, agent)
		test(func(action, payload string, wantOK bool) json.RawMessage {
			t.Helper()
			if err := wsjson.Write(ctx, conn, Request{ReqID: action, Action: action, Payload: json.RawMessage(payload)}); err != nil {
				t.Fatal(err)
			}
			var res struct {
				ReqID string          `json:"reqId"`
				OK    bool            `json:"ok"`
				Data  json.RawMessage `json:"data"`
				Error string          `json:"error"`
			}
			if err := wsjson.Read(ctx, conn, &res); err != nil || res.ReqID != action || res.OK != wantOK {
				t.Fatalf("%s: %+v, %v", action, res, err)
			}
			return res.Data
		})
	}
	withServer("local", "bash", func(call func(string, string, bool) json.RawMessage) {
		call("new_workspace", `{"workspace_id":"team"}`, true)
		check(call("snapshot", "", true), "team", "")
		call("send", `{"workspace_id":"team","text":"no active target"}`, false)
		call("send", `{"workspace_id":"local","agent_id":"bash","text":"late send"}`, false)
		call("use_workspace", `{"workspace_id":"local"}`, true)
		check(call("snapshot", "", true), "local", "bash")
		call("use_workspace", `{"workspace_id":"team"}`, true)
		check(call("snapshot", "", true), "team", "")
	})
	withServer("team", "", func(call func(string, string, bool) json.RawMessage) {
		call("new_workspace", `{"workspace_id":"team"}`, false)
		call("new_agent", `{"workspace_id":"team","agent_id":"explorer"}`, true)
		check(call("snapshot", "", true), "team", "explorer")
	})
	withServer("team", "explorer", func(_ func(string, string, bool) json.RawMessage) {})
}
