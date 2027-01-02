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
	"github.com/akzj/zeroloop/internal/llmcatalog"
	sp "github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestDelegatedRoundTrip(t *testing.T) {
	ctx := t.Context()
	var turns atomic.Int32
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		content, _ := io.ReadAll(r.Body)
		body := string(content)
		if r.URL.Path == "/messages" {
			if strings.Contains(body, "spawn_agent") || strings.Contains(body, "private-context") || strings.Count(body, "child-skill") != 1 || !strings.Contains(body, "assigned-work") || strings.Index(body, "child-skill") > strings.Index(body, "assigned-work") {
				t.Error("child input or tools")
			}
			fmt.Fprint(w, `{"id":"m","type":"message","role":"assistant","content":[{"type":"text","text":"verified"}],"stop_reason":"end_turn","usage":{"input_tokens":4,"output_tokens":3}}`)
			return
		}
		if !strings.Contains(body, "spawn_agent") || strings.Count(body, "primary-skill") != 1 || strings.Contains(body, "child-skill") {
			t.Error("primary skill or tools")
		}
		turn := turns.Add(1)
		switch turn {
		case 1:
			if strings.Index(body, "primary-skill") > strings.Index(body, "private-context") {
				t.Error("lost last user position")
			}
			fmt.Fprint(w, `{"id":"first","status":"completed","output":[{"type":"function_call","call_id":"c1","name":"spawn_agent","arguments":"{\"id\":\"review\",\"intent\":\"Delegate review\",\"message\":\"assigned-work\"}"}]}`)
			return
		case 2:
			if strings.Index(body, "primary-skill") > strings.Index(body, "function_call") || !strings.Contains(body, "sub-review") {
				t.Error("split call/result or missing receipt")
			}
		case 3:
			if !strings.Contains(body, "verified") {
				t.Error("report missing")
			}
		default:
			t.Error("unexpected extra inference")
		}
		fmt.Fprintf(w, `{"id":"r%d","status":"completed","output":[{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"turn%d"}]}],"usage":{"input_tokens":12,"output_tokens":3}}`, turn, turn)
	}))
	defer provider.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: provider.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	tasks := make(chan toolRequest, 2)
	reports := make(chan toolRequest, 2)
	done := make(chan bool, 2)
	center := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/llm-binding":
			var ref sp.ChatRef
			json.NewDecoder(r.Body).Decode(&ref)
			b := sp.ModelBinding{Model: sp.AstraModel, APIKey: "fixture", BaseURL: provider.URL, SystemSkill: "primary-skill", CanDelegate: true}
			if ref.AgentID == "sub-review" {
				b.Model = sp.DeepSeekFlashModel
				b.SystemSkill = "child-skill"
				b.CanDelegate = false
			}
			json.NewEncoder(w).Encode(b)
		case "/v1/agent-tools/spawn_agent", "/v1/agent-tools/report_task":
			var q toolRequest
			if json.NewDecoder(r.Body).Decode(&q) != nil || q.DeliveryID == "" {
				t.Error("bad delivery")
			}
			if q.AgentID == "main" {
				tasks <- q
				fmt.Fprint(w, `{"agent_id":"sub-review"}`)
			} else {
				reports <- q
				fmt.Fprint(w, `{"status":"queued"}`)
			}
		case "/v1/agent-tools/send_to":
			source := r.Header.Get("X-Zeroloop-Source-Event")
			switch source {
			case "task:1":
				checkTextReply(t, w, r, "verified")
			case "report:1":
				checkTextReply(t, w, r, "turn3")
				done <- true
			default:
				checkTextReply(t, w, r, "turn2")
			}
		case "/v1/usage", "/v1/budget", "/v1/agent-tools/history":
			fmt.Fprint(w, "{}")
		default:
			t.Errorf("unexpected endpoint %s", r.URL.Path)
			w.WriteHeader(400)
		}
	}))
	defer center.Close()
	catalog := llmcatalog.Catalog{}
	for _, m := range []string{sp.AstraModel, sp.DeepSeekFlashModel} {
		catalog[m] = llmcatalog.Entry{Model: m, BaseURL: provider.URL, CAFile: ca, ContextWindow: 512000, AutoCompact: 64000}
	}
	session, err := Open(ctx, Config{MeterUsage: true, RouteProfiles: true, Catalog: catalog, ReplyKeys: testReplyKeys{}, ToolHTTP: center.Client(), ToolBaseURL: center.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close(ctx)
	if _, err = session.testMessage(ctx, "ws", "main", "private-context", centerpolicy.Subject{}); err != nil {
		t.Fatal(err)
	}
	post := func(ch chan toolRequest, id, agent, want string, seq uint64) {
		t.Helper()
		select {
		case q := <-ch:
			if q.Message != want {
				t.Fatal(q.Message)
			}
			d := sp.ChatDelivery(sp.ChatMessage{ID: id, WorkspaceID: "ws", AgentID: agent, Kind: sp.ChatUser, FromAgent: q.AgentID, Text: q.Message})
			d.WorkspaceSeq = seq
			d.AgentSeq = seq - 1
			if err := session.Post(ctx, d); err != nil {
				t.Fatal(err)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("missing", id)
		}
	}
	post(tasks, "task:1", "sub-review", "assigned-work", 2)
	post(reports, "report:1", "main", "verified", 3)
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("parent did not wake")
	}
}

func TestDSInjectionKeepsToolPair(t *testing.T) {
	m := injectDS([]dsMessage{dsUser("task"), {Role: "assistant", Content: []dsBlock{{Type: "tool_use"}}}, {Role: "user", Content: []dsBlock{{Type: "tool_result"}}}}, "skill")
	if len(m) != 3 || len(m[0].Content) != 2 || !strings.Contains(m[0].Content[1].Text, "skill") || len(m[2].Content) != 1 || m[2].Content[0].Type != "tool_result" {
		t.Fatal(m)
	}
}
