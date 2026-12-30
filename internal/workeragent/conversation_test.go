package workeragent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/chatimages"
	"github.com/akzj/zeroloop/internal/keyservice"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/internal/workeragent/prompts"
	"github.com/akzj/zeroloop/pkg/engine"
)

func TestConversationInstructionsAndLongRunsReachBothProviders(t *testing.T) {
	// A single activation must continue past both former limits (4 and 12)
	// until the model explicitly calls wait.
	testConversationInstructions(t, 20)
}

func TestConversationPromptDelivery(t *testing.T) {
	testConversationInstructions(t, 2)
}

func testConversationInstructions(t *testing.T, waitAt int32) {
	t.Helper()
	for _, provider := range []string{"chat", "responses"} {
		t.Run(provider, func(t *testing.T) {
			for _, withCenter := range []bool{true, false} {
				t.Run(map[bool]string{true: "with Center", false: "without Center"}[withCenter], func(t *testing.T) {
					var requests atomic.Int32
					model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						turn := requests.Add(1)
						body, err := io.ReadAll(r.Body)
						if err != nil {
							t.Error(err)
						}
						var request struct {
							Instructions string
							Messages     []struct{ Role, Content string }
						}
						if err := json.Unmarshal(body, &request); err != nil {
							t.Error(err)
						}
						instructions := request.Instructions
						if provider == "chat" {
							if len(request.Messages) == 0 || request.Messages[0].Role != "system" {
								t.Error("missing system message")
							} else {
								instructions = request.Messages[0].Content
							}
						}
						if !strings.Contains(instructions, "# Autonomy and persistence") || !strings.Contains(instructions, "# Working in ZeroLoop") {
							t.Error("missing Codex behavior or ZeroLoop policy in the provider request")
						}
						env := prompts.Environment{Communication: withCenter}
						if instructions != env.Instructions("") {
							t.Errorf("unexpected instructions: %q", instructions)
						}
						if strings.Contains(string(body), "Continue from the current context.") != (turn > 1) {
							t.Error("unexpected continuation instruction")
						}
						w.Header().Set("Content-Type", "application/json")
						if turn < waitAt {
							if provider == "chat" {
								io.WriteString(w, `{"id":"c","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"draft"}}]}`)
							} else {
								io.WriteString(w, `{"id":"r","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"draft"}]}]}`)
							}
							return
						}
						if provider == "chat" {
							io.WriteString(w, `{"id":"c","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","tool_calls":[{"type":"function","id":"call_wait","function":{"name":"wait","arguments":"{}"}}]}}]}`)
						} else {
							io.WriteString(w, `{"id":"r","status":"completed","output":[{"type":"function_call","call_id":"call_wait","name":"wait","arguments":"{}"}]}`)
						}
					}))
					defer model.Close()

					ca := filepath.Join(t.TempDir(), "ca.pem")
					if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: model.Certificate().Raw}), 0600); err != nil {
						t.Fatal(err)
					}
					cfg := Config{
						Provider: provider, BaseURL: model.URL + "/v1", Model: "fixture",
						CAFile: ca, Timeout: 5 * time.Second,
					}
					if withCenter {
						cfg.ToolHTTP, cfg.ToolBaseURL = model.Client(), model.URL
					}
					sess, err := Open(t.Context(), cfg)
					if err != nil {
						t.Fatal(err)
					}
					defer sess.Close(t.Context())
					if _, err := sess.testMessage(t.Context(), "ws", "agent", "Investigate the feature", centerpolicy.Subject{}); err != nil {
						t.Fatal(err)
					}
					if requests.Load() != waitAt {
						t.Fatalf("expected wait on turn %d, got %d requests", waitAt, requests.Load())
					}
				})
			}
		})
	}
}

func TestConversationDeliverySequence(t *testing.T) {
	type turn struct {
		name, args, after string
	}
	opening := turn{"send_to", `{"id":"user","message":"我会检查在线 Executor，并汇报名称。"}`, ""}
	wait := turn{"wait", "{}", ""}
	for _, scenario := range []struct {
		name  string
		turns []turn
		want  []string
	}{
		{"direct", []turn{{"send_to", `{"id":"user","message":"42"}`, ""}, wait}, []string{"send:42"}},
		{"investigation", []turn{
			{"list_executors", "{}", ""},
			{"send_to", `{"id":"user","message":"已核对，在线节点是 fixture。"}`, "fixture"}, wait,
		}, []string{"lookup", "send:已核对，在线节点是 fixture。"}},
		{"tool failure", []turn{
			opening, {"list_executors", "{}", "delivered"},
			{"send_to", `{"id":"user","message":"查询被拒绝，在线节点无法确认。"}`, "403"}, wait,
		}, []string{"send:我会检查在线 Executor，并汇报名称。", "lookup", "send:查询被拒绝，在线节点无法确认。"}},
		{"async completion", []turn{
			{"send_to", `{"id":"user","message":"我会提交 hello 并汇报退出码。"}`, ""},
			{"exec_command", `{"executor_id":"fixture","intent":"Print hello.","shell":"echo hello"}`, "delivered"},
			{"wait", "{}", "accepted"},
			{"send_to", `{"id":"user","message":"hello 已结束，退出码 0。"}`, "job_finished"}, wait,
		}, []string{"send:我会提交 hello 并汇报退出码。", "submit", "send:hello 已结束，退出码 0。"}},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			var requests atomic.Int32
			model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				i := int(requests.Add(1)) - 1
				if i >= len(scenario.turns) {
					t.Error("unexpected model request")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				step := scenario.turns[i]
				body, err := io.ReadAll(r.Body)
				if err != nil || (step.after != "" && !strings.Contains(string(body), step.after)) {
					t.Errorf("turn %d: expected %q in model context, read error %v", i, step.after, err)
				}
				if i == 0 {
					var request struct{ Instructions string }
					env := prompts.Environment{Communication: true, Jobs: true}
					if json.Unmarshal(body, &request) != nil || request.Instructions != env.Instructions("") {
						t.Error("unexpected Executor environment instructions")
					}
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"id":"r%d","status":"completed","output":[{"type":"function_call","call_id":"turn-%d","name":%q,"arguments":%q}]}`, i, i, step.name, step.args)
			}))
			defer model.Close()

			var mu sync.Mutex
			var timeline []string
			var jobID, sourceID string
			center := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/v1/agent-tools/history":
					io.WriteString(w, `{}`)
				case "/v1/agent-tools/send_to":
					var q toolRequest
					if json.NewDecoder(r.Body).Decode(&q) != nil || q.Recipient != "user" {
						t.Error("expected a user-visible message")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if q.Message != "" || q.Ref == nil {
						t.Error("plaintext reply")
						w.WriteHeader(400)
						return
					}
					scope := centerprotocol.ImageScope{ChatRef: q.ChatRef, ID: centerprotocol.ReplyID(q.WorkspaceID, q.AgentID, q.Recipient, q.DeliveryID)}
					opened, openErr := chatimages.Open(scope, *q.Ref, "", make([]byte, 32), q.Sealed)
					if openErr != nil {
						t.Error(openErr)
						w.WriteHeader(400)
						return
					}
					timeline = append(timeline, "send:"+opened.Text)
					fmt.Fprintf(w, `{"id":"user","status":"delivered","message_id":%q}`, scope.ID)
				case "/v1/agent-tools/list_executors":
					timeline = append(timeline, "lookup")
					if scenario.name == "tool failure" {
						w.WriteHeader(http.StatusForbidden)
						return
					}
					io.WriteString(w, `[{"id":"fixture","online":true}]`)
				case "/v1/agent-tools/read_job":
					w.WriteHeader(http.StatusNotFound)
				case "/v1/jobs":
					var q struct{ ID string }
					if err := json.NewDecoder(r.Body).Decode(&q); err != nil || q.ID == "" {
						t.Error("expected a job identifier")
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					jobID = q.ID
					sourceID = r.Header.Get("X-Zeroloop-Source-Event")
					timeline = append(timeline, "submit")
					fmt.Fprintf(w, `{"id":%q,"state":"queued"}`, jobID)
				default:
					t.Errorf("unexpected Center endpoint %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer center.Close()

			ca := filepath.Join(t.TempDir(), "ca.pem")
			if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: model.Certificate().Raw}), 0600); err != nil {
				t.Fatal(err)
			}
			_, signKey, err := ed25519.GenerateKey(rand.Reader)
			if err != nil {
				t.Fatal(err)
			}
			session, err := Open(ctx, Config{
				ReplyKeys: testReplyKeys{}, Provider: "responses", BaseURL: model.URL + "/v1", Model: "fixture",
				CAFile: ca, Timeout: 3 * time.Second, ToolHTTP: center.Client(), ToolBaseURL: center.URL,
				Jobs: &JobClient{WorkerID: "worker-a", HTTP: center.Client(), BaseURL: center.URL,
					SignKey: signKey, KeyService: jobFixture{key: make([]byte, 32)}},
			})
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close(t.Context())

			if _, err := session.testMessage(ctx, "ws", "agent", scenario.name, centerpolicy.Subject{}); err != nil {
				t.Fatal(err)
			}
			if scenario.name == "async completion" {
				mu.Lock()
				id, origin, before := jobID, sourceID, slices.Clone(timeline)
				mu.Unlock()
				if id == "" || origin == "" || !slices.Equal(before, scenario.want[:2]) {
					t.Fatalf("before completion: %v", before)
				}
				ref := engine.AgentRef{WorkspaceID: "ws", AgentID: "agent"}
				d := storeprotocol.InboxDelivery{
					ChatRef: storeprotocol.ChatRef{WorkspaceID: "ws", AgentID: "agent"},
					Event: engine.Event{ID: "job:" + id, OriginID: origin, Kind: engine.ExternalEvent, WorkspaceSeq: 2, AgentSeq: 2,
						Payload: json.RawMessage(fmt.Sprintf(`{"type":"job_finished","job_id":%q,"executor_id":"fixture","state":"finished","exit_code":0}`, id))},
				}
				if err := session.Post(ctx, d); err != nil {
					t.Fatal(err)
				}
				for {
					status, err := session.eng.Status(ctx, ref)
					if err != nil || status.Failure != "" {
						t.Fatalf("asynchronous continuation: %v %v", status, err)
					}
					if status.State == engine.Waiting && status.Pending == 0 {
						break
					}
					select {
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					case <-time.After(10 * time.Millisecond):
					}
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(timeline, scenario.want) || int(requests.Load()) != len(scenario.turns) {
				t.Fatalf("got timeline %v and %d model requests, want %v and %d requests",
					timeline, requests.Load(), scenario.want, len(scenario.turns))
			}
		})
	}
}

type testReplyKeys struct{}

func (testReplyKeys) CreateReplyKey(context.Context, centerprotocol.ImageScope) (*keyservice.ImageGrant, error) {
	return &keyservice.ImageGrant{Key: make([]byte, 32), Ref: centerprotocol.ImageRef{Direction: centerprotocol.ChatAssistant, Format: 4, Version: strings.Repeat("a", 32), Wrapped: "dGVzdA=="}}, nil
}

type retryReplyKeys struct{ calls atomic.Int32 }

func (k *retryReplyKeys) CreateReplyKey(ctx context.Context, s centerprotocol.ImageScope) (*keyservice.ImageGrant, error) {
	if k.calls.Add(1) > 1 {
		return &keyservice.ImageGrant{Committed: true}, nil
	}
	return testReplyKeys{}.CreateReplyKey(ctx, s)
}
func TestEncryptedReplyLostReceipt(t *testing.T) {
	var sends atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sends.Add(1)
		data, _ := io.ReadAll(r.Body)
		if strings.Contains(string(data), "private reply") {
			t.Error("plaintext in request")
		}
		w.WriteHeader(200)
	}))
	defer srv.Close()
	tool := agentTools{replyKeys: &retryReplyKeys{}, control: &toolClient{base: srv.URL, http: srv.Client()}}
	q := toolRequest{ChatRef: centerprotocol.ChatRef{WorkspaceID: "ws", AgentID: "a"}, Recipient: "user", Message: "private reply", DeliveryID: "1"}
	if _, err := tool.sendReply(t.Context(), "src", q); err != toolHTTPError(503) {
		t.Fatal("expected ambiguous result", err)
	}
	got, err := tool.sendReply(t.Context(), "src", q)
	if err != nil || got["status"] != "delivered" || sends.Load() != 1 {
		t.Fatal("duplicate or lost reply", err)
	}
}
