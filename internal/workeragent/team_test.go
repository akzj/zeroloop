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
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/llmcatalog"
	sp "github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/internal/workeragent/modelinput"
	"github.com/akzj/zeroloop/protocol"
)

func TestDelegatedRoundTrip(t *testing.T) {
	ctx := t.Context()
	var turns, childTurns atomic.Int32
	childBusy := make(chan struct{})
	corrected := make(chan struct{})
	parentIdle := make(chan struct{})
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		content, _ := io.ReadAll(r.Body)
		body := string(content)
		if r.URL.Path == "/messages" {
			if !strings.Contains(body, `"name":"send_message"`) || strings.Contains(body, "list_agents") || strings.Contains(body, "spawn_agent") || strings.Contains(body, "private-context") || strings.Count(body, "child-skill") != 1 || !strings.Contains(body, "assigned-work") {
				t.Error("child input or tools")
			}
			switch childTurns.Add(1) {
			case 4:
				if !strings.Contains(body, "Changes since v2") || strings.Contains(body, "previous-release") || !strings.Contains(body, "Respond directly") || !strings.Contains(body, "private-question") || strings.Contains(body, "automatic delivery to the parent") {
					t.Error("wrong direct routing")
				}
				fmt.Fprint(w, `{"id":"direct","type":"message","role":"assistant","content":[{"type":"text","text":"private-answer"}],"stop_reason":"end_turn","usage":{"input_tokens":4,"output_tokens":3}}`)
				return
			case 1:
				if !strings.Contains(body, "automatic delivery to the parent") {
					t.Error("missing delegated routing")
				}
				if strings.Index(body, "child-skill") > strings.Index(body, "assigned-work") {
					t.Error("lost last delegated input position")
				}
				fmt.Fprint(w, `{"id":"m1","type":"message","role":"assistant","content":[{"type":"tool_use","id":"up","name":"send_message","input":{"agent":"parent","message":"schema-conflict","intent":"Flag schema conflict"}}],"stop_reason":"tool_use","usage":{"input_tokens":4,"output_tokens":3}}`)
				return
			case 2:
				if !strings.Contains(body, "queued") {
					t.Error("child did not receive send receipt")
				}
				close(childBusy)
				// Hold a live inference while the parent's correction arrives.
				select {
				case <-corrected:
				case <-time.After(4 * time.Second):
					t.Error("no correction")
				}
				fmt.Fprint(w, `{"id":"m2","type":"message","role":"assistant","content":[{"type":"tool_use","id":"focus","name":"intent_get","input":{"id":null,"intent":"Check original objective"}}],"stop_reason":"tool_use","usage":{"input_tokens":4,"output_tokens":3}}`)
				return
			case 3:
				if !strings.Contains(body, "preserve-schema") {
					t.Error("correction not consumed before next inference")
				}
			default:
				t.Error("unexpected child inference")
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
			if !strings.Contains(body, "schema-conflict") || !strings.Contains(body, "update") {
				t.Error("update missing")
			}
			fmt.Fprintf(w, `{"id":"third","status":"completed","output":[{"type":"function_call","call_id":"c2","name":"send_to","arguments":%q}]}`, `{"id":"sub-review","intent":"Correct scope","message":"preserve-schema"}`)
			return
		case 4:
			fmt.Fprint(w, `{"id":"fourth","status":"completed","output":[{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":""}]}]}`)
			close(parentIdle)
			return
		case 5:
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
				if childTurns.Load() < 3 {
					b.SystemSkill += " previous-release"
					b.SkillRelease = "implementation v2"
				} else {
					b.SystemSkill += " Changes since v2"
					b.SkillRelease = "implementation v3"
				}
				b.CanDelegate = false
				b.CanMessageParent = true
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
			case "task:1", "update:1":
				var q toolRequest
				if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
					t.Error(err)
				}
				if source == "task:1" && q.Recipient == "parent" {
					reports <- q
				} else if source == "update:1" && q.Recipient == "sub-review" {
					tasks <- q
				} else {
					t.Error("wrong recipient")
				}
				fmt.Fprint(w, `{"status":"queued","message_id":"update:1"}`)
			case "task:2":
				checkTextReply(t, w, r, "verified")
			case "report:1":
				checkTextReply(t, w, r, "turn5")
				done <- true
			default:
				if childTurns.Load() == 4 {
					checkTextReply(t, w, r, "private-answer")
				} else {
					checkTextReply(t, w, r, "turn2")
				}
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
	session, err := Open(ctx, Config{IntentEnabled: true, MeterUsage: true, RouteProfiles: true, Catalog: catalog, ReplyKeys: testReplyKeys{}, ToolHTTP: center.Client(), ToolBaseURL: center.URL})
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
			d.AgentSeq = (seq + 1) / 2
			if err := session.Post(ctx, d); err != nil {
				t.Fatal(err)
			}
		case <-time.After(4 * time.Second):
			t.Fatal("missing", id)
		}
	}
	post(tasks, "task:1", "sub-review", "assigned-work", 2)
	select {
	case <-childBusy:
	case <-time.After(4 * time.Second):
		t.Fatal("child did not continue after sending")
	}
	post(reports, "update:1", "main", "schema-conflict", 3)
	post(tasks, "task:2", "sub-review", "preserve-schema", 4)
	select {
	case <-parentIdle:
	case <-time.After(4 * time.Second):
		t.Fatal("parent did not finish correction")
	}
	close(corrected)
	post(reports, "report:1", "main", "verified", 5)
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("parent did not wake")
	}
	ref := protocol.AgentRef{WorkspaceID: "ws", AgentID: "sub-review"}
	if snap := session.Control(ctx, ref, "status"); snap.LastSkill != "implementation v2" {
		t.Fatalf("unexpected previous skill %q", snap.LastSkill)
	}
	if answer, err := session.testMessage(ctx, "ws", "sub-review", "private-question", centerpolicy.Subject{}); err != nil || answer != "private-answer" || len(reports) != 0 {
		t.Fatalf("direct answer %q, err=%v, reports=%d", answer, err, len(reports))
	}
	if snap := session.Control(ctx, ref, "status"); snap.LastSkill != "implementation v3" {
		t.Fatalf("unexpected worker skill %q", snap.LastSkill)
	}
}

func TestDSInjectionKeepsToolPair(t *testing.T) {
	m := injectDS([]dsMessage{dsUser("task"), {Role: "assistant", Content: []dsBlock{{Type: "tool_use"}}}, {Role: "user", Content: []dsBlock{{Type: "tool_result"}}}}, "skill")
	if len(m) != 3 || len(m[0].Content) != 2 || !strings.Contains(m[0].Content[1].Text, "skill") || len(m[2].Content) != 1 || m[2].Content[0].Type != "tool_result" {
		t.Fatal(m)
	}
}

func TestTeamToolScope(t *testing.T) {
	all := []string{"read_file", "send_to", "send_message", "spawn_agent", "list_agents"}
	child := sp.ModelBinding{SystemSkill: "child", CanMessageParent: true}
	for _, c := range []struct {
		binding      sp.ModelBinding
		source, text string
		n            int
	}{
		{sp.ModelBinding{}, "task:1", "", 1},
		{child, "task:1", "child", 3},
		{child, "user:1", "child", 3},
		{sp.ModelBinding{SystemSkill: "child"}, "user:1", "child", 1},
		{sp.ModelBinding{CanDelegate: true, SystemSkill: "parent"}, "update:1", "parent", 5},
	} {
		skill := inferenceSkill(c.binding, c.source)
		got := modelinput.VisibleTools(modelinput.WithSkill(t.Context(), skill), all, func(name string) string { return name })
		if strings.Split(skill.Text, "\n")[0] != c.text || !slices.Equal(got, all[:c.n]) {
			t.Errorf("%s: skill=%+v tools=%v", c.source, skill, got)
		}
	}
}
