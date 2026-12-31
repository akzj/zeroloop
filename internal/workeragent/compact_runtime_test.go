package workeragent

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/akzj/zeroloop/internal/workeragent/compact"
	"github.com/akzj/zeroloop/internal/workeragent/openairesponses"
	"github.com/akzj/zeroloop/pkg/engine"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
	"github.com/openai/openai-go/v4/responses"
)

type compactStub func(context.Context) (*responses.Response, error)

func (f compactStub) New(ctx context.Context, _ responses.ResponseNewParams, _ ...option.RequestOption) (*responses.Response, error) {
	return f(ctx)
}

func compactFixture() engine.ModelInput {
	return engine.ModelInput{Agent: protocol.AgentRef{WorkspaceID: "w", AgentID: "a"}, LastModelInputThrough: 1,
		History: imageTestHistory{{Seq: 1, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`"old"`)}}}}
}

func compactHook(t *testing.T, cfg Config, f compactStub) engine.UpdateContext {
	t.Helper()
	return compactClientHook(t, cfg, f)
}

func compactClientHook(t *testing.T, cfg Config, f openairesponses.Client) engine.UpdateContext {
	t.Helper()
	agent, err := openairesponses.New(f, openairesponses.Options{Model: "fixture", ContinuationInstruction: "continue", Tools: []openairesponses.Tool{{Name: "lookup", Parameters: map[string]any{"type": "object"}}}})
	if err != nil {
		t.Fatal(err)
	}
	return autoCompact(cfg, f, agent)
}

func compactResponse(text string) string {
	return fmt.Sprintf(`{"id":"r","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":%q}]}]}`, text)
}

const intentReply = `{"intent":"remember"}`
const selectionReply = `{"blocks_to_remove":["B1"],"summary":"saved"}`

func TestCompactPhaseBudgetsAndRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		start := time.Now()
		hook := compactHook(t, Config{AutoCompactLimit: 1, Timeout: time.Minute}, func(ctx context.Context) (*responses.Response, error) {
			calls++
			deadline, _ := ctx.Deadline()
			if calls <= 2 && time.Until(deadline) != 150*time.Second {
				t.Fatalf("phase %d: budget %s", calls, time.Until(deadline))
			}
			if calls == 2 {
				return nil, &openai.Error{StatusCode: 429}
			}
			time.Sleep(70 * time.Second)
			text := intentReply
			if calls == 3 {
				text = selectionReply
			}
			var r responses.Response
			if err := json.Unmarshal([]byte(compactResponse(text)), &r); err != nil {
				t.Fatal(err)
			}
			return &r, nil
		})
		applied := 0
		hook(t.Context(), compactFixture(), &modelcontext.Usage{TotalTokens: 212499}, func(summary string, remove []history.Seq) error {
			applied++
			if summary != "saved" || len(remove) != 1 || remove[0] != 1 {
				t.Fatal("wrong selection")
			}
			return nil
		})
		if calls != 3 || applied != 1 || time.Since(start) != 140*time.Second+250*time.Millisecond {
			t.Fatalf("calls=%d applied=%d elapsed=%s", calls, applied, time.Since(start))
		}
	})
}

func TestCompactTimeoutCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		hook := compactHook(t, Config{AutoCompactLimit: 1, CompactTimeout: 10 * time.Second}, func(ctx context.Context) (*responses.Response, error) {
			calls++
			<-ctx.Done()
			return nil, ctx.Err()
		})
		run := func(id protocol.AgentID, manual bool, want int) {
			in := compactFixture()
			in.Agent.AgentID = id
			in.ManualCompact = manual
			hook(t.Context(), in, &modelcontext.Usage{TotalTokens: 212499}, func(string, []history.Seq) error { t.Fatal("applied failed plan"); return nil })
			if calls != want {
				t.Fatalf("%s manual=%v calls=%d want=%d", id, manual, calls, want)
			}
		}
		start := time.Now()
		run("a", false, 1)
		if time.Since(start) != 5*time.Second {
			t.Fatal("phase timeout ignored")
		}
		run("a", false, 1)
		run("b", false, 2)
		run("a", true, 3)
		run("a", false, 3)
		time.Sleep(compactCooldown)
		run("a", false, 4)
	})
}

func TestCompactHTTPIndependentTimeout(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Input json.RawMessage }
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		time.Sleep(60 * time.Millisecond)
		text := intentReply
		if body.Input[0] == '"' {
			text = selectionReply
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, compactResponse(text))
	}))
	defer server.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	_, update, closeClient, err := directModel(Config{Model: "fixture", Provider: "responses", CAFile: ca, BaseURL: server.URL, Timeout: 10 * time.Millisecond, IdleTimeout: 10 * time.Millisecond, AutoCompactLimit: 1, CompactTimeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer closeClient()
	applied := false
	update(t.Context(), compactFixture(), &modelcontext.Usage{TotalTokens: 2}, func(string, []history.Seq) error { applied = true; return nil })
	if !applied {
		t.Fatal("compaction inherited regular inference deadline")
	}
}

func TestCompactFailureDump(t *testing.T) {
	dir := t.TempDir()
	hook := compactHook(t, Config{AutoCompactLimit: 1, DevCompactDumps: true, StateDir: dir}, func(context.Context) (*responses.Response, error) {
		return nil, &openai.Error{StatusCode: 400, Message: "private upstream detail"}
	})
	hook(t.Context(), compactFixture(), &modelcontext.Usage{TotalTokens: 2}, func(string, []history.Seq) error { t.Fatal("unexpected apply"); return nil })
	files, _ := filepath.Glob(filepath.Join(dir, "compact", "*", "*.json"))
	if len(files) != 2 || filepath.Base(files[0]) != "before.json" || filepath.Base(files[1]) != "error.json" {
		t.Fatalf("files: %v", files)
	}
	raw, err := os.ReadFile(files[1])
	if err != nil || strings.Contains(string(raw), "private") || !strings.Contains(string(raw), `"phase": "intent"`) || !strings.Contains(string(raw), `"http_status": 400`) {
		t.Fatalf("invalid error metadata: %s %v", raw, err)
	}
}

func TestCompactRetryCancellationAndLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		hook := compactHook(t, Config{AutoCompactLimit: 1}, func(context.Context) (*responses.Response, error) {
			calls++
			return nil, &openai.Error{StatusCode: 503}
		})
		run := func(ctx context.Context) {
			hook(ctx, compactFixture(), &modelcontext.Usage{TotalTokens: 2}, func(string, []history.Seq) error {
				t.Error("failed compaction changed context")
				return nil
			})
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		go run(ctx)
		synctest.Wait()
		cancel()
		synctest.Wait()
		if calls != 1 {
			t.Fatalf("canceled request: %d calls", calls)
		}
		// Cancellation does not start cooldown. A fresh run still gets its full budget.
		run(t.Context())
		if calls != 7 {
			t.Fatalf("wanted one canceled attempt plus six failed attempts; got %d", calls)
		}
	})
}

func TestSelectionRetryKeepsIntentAndValidatesWholePlan(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, recoverPlan := range []bool{true, false} {
			calls, applied := 0, 0
			hook := compactHook(t, Config{AutoCompactLimit: 1}, func(ctx context.Context) (*responses.Response, error) {
				calls++
				text := `{"blocks_to_remove":["B1","B2"],"summary":"invalid"}`
				switch calls {
				case 1:
					text = intentReply
				case 2:
					text = `{"blocks_to_remove":[1]}`
				case 3:
					text = `{"blocks_to_remove":["B1","B1"]}`
				case 4:
					text = `{"blocks_to_remove":["999"]}`
				case 6:
					if recoverPlan {
						text = selectionReply
					}
				}
				var r responses.Response
				if err := json.Unmarshal([]byte(compactResponse(text)), &r); err != nil {
					t.Fatal(err)
				}
				return &r, nil
			})
			in := compactFixture()
			in.History = append(in.History.(imageTestHistory), history.Entry{Seq: 2, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`"protected"`)}})
			hook(t.Context(), in, &modelcontext.Usage{TotalTokens: 2}, func(summary string, ids []history.Seq) error {
				applied++
				if summary != "saved" || len(ids) != 1 || ids[0] != 1 {
					t.Fatal("invalid plan applied")
				}
				return nil
			})
			if recoverPlan && (calls != 6 || applied != 1) || !recoverPlan && (calls != 7 || applied != 0) {
				t.Fatalf("recover=%v calls=%d applied=%d", recoverPlan, calls, applied)
			}
		}
	})
}

type selectionClient func(responses.ResponseNewParams) string

func (f selectionClient) New(_ context.Context, p responses.ResponseNewParams, _ ...option.RequestOption) (*responses.Response, error) {
	var r responses.Response
	err := json.Unmarshal([]byte(compactResponse(f(p))), &r)
	return &r, err
}

func TestSelectionRepairFeedback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, recoverPlan := range []bool{false, true} {
			dir := t.TempDir()
			intents, applied := 0, 0
			prompts := map[string]bool{}
			client := selectionClient(func(p responses.ResponseNewParams) string {
				if p.Input.OfString.Value == "" {
					intents++
					return intentReply
				}
				prompt := p.Instructions.Value
				if prompts[prompt] || strings.Contains(prompt, "private-text") {
					t.Fatal("repeated request or unsafe feedback")
				}
				prompts[prompt] = true
				n := len(prompts)
				if n > 1 {
					for _, want := range []string{fmt.Sprintf("第 %d 次选择", n), "allowed_ids 共 2 项", "915", "919", "B1", "selection_disallowed_id"} {
						if !strings.Contains(prompt, want) {
							t.Fatalf("missing feedback: %s", want)
						}
					}
				}
				if n >= 3 && !strings.Contains(prompt, "与第 1 次完全相同") {
					t.Fatal("repeated response not detected")
				}
				if recoverPlan && n == 3 {
					return `{"blocks_to_remove":["B1"],"summary":"saved"}`
				}
				return `{"blocks_to_remove":["B1","915","919","B1","private-text"],"summary":"private-text"}`
			})
			hook := compactClientHook(t, Config{AutoCompactLimit: 1, DevCompactDumps: true, StateDir: dir}, client)
			in := compactFixture()
			in.LastModelInputThrough = 917
			in.History = imageTestHistory{
				{Seq: 913, Message: protocol.Message{Kind: protocol.ToolCall, ToolName: "read_job", CallID: "call"}},
				{Seq: 914, Message: protocol.Message{Kind: protocol.ExternalEvent, Payload: json.RawMessage(`"event"`)}},
				{Seq: 915, Message: protocol.Message{Kind: protocol.ToolResult, CallID: "call", Payload: json.RawMessage(`"ok"`)}},
				{Seq: 919, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`"new"`)}},
			}
			hook(t.Context(), in, &modelcontext.Usage{TotalTokens: 2}, func(summary string, ids []history.Seq) error {
				applied++
				if summary != "saved" || fmt.Sprint(ids) != "[913 915]" {
					t.Fatal("invalid removal")
				}
				return nil
			})
			if intents != 1 {
				t.Fatalf("intent calls %d", intents)
			}
			if recoverPlan {
				if applied != 1 || len(prompts) != 3 {
					t.Fatalf("repair failed, applied=%d requests=%d", applied, len(prompts))
				}
				continue
			}
			if applied != 0 || len(prompts) != 6 {
				t.Fatal("invalid retry limit or unsafe apply")
			}
			files, _ := filepath.Glob(filepath.Join(dir, "compact", "*", "error.json"))
			if len(files) != 1 {
				t.Fatal("missing failure dump")
			}
			raw, err := os.ReadFile(files[0])
			var failure compact.Failure
			if err != nil || strings.Contains(string(raw), "private-text") || json.Unmarshal(raw, &failure) != nil || len(failure.Rejections) != 6 {
				t.Fatal("invalid rejection metadata")
			}
			last := failure.Rejections[5]
			if last.RepeatOf != 1 || len(last.Digest) != 64 || last.Allowed != 2 || last.Attempt != 6 || fmt.Sprint(last.Invalid) != "[915 919 [redacted]]" || fmt.Sprint(last.Duplicates) != "[B1]" {
				t.Fatalf("bad diagnostics %+v", last)
			}
		}
	})
}

type compactRoundTrip func(*http.Request) (*http.Response, error)

func (f compactRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestFlashCompactRetriesOnlyRejectedPhase(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		in := compactFixture()
		in.History = append(in.History.(imageTestHistory), history.Entry{Seq: 2, Message: protocol.Message{Kind: protocol.UserMessage, Payload: json.RawMessage(`"goal"`)}})
		in.LastModelInputThrough = 2
		count := 0
		client := &http.Client{Transport: compactRoundTrip(func(req *http.Request) (*http.Response, error) {
			var p dsRequest
			if err := json.NewDecoder(req.Body).Decode(&p); err != nil {
				t.Fatal(err)
			}
			count++
			if count <= 3 {
				tail := p.Messages[len(p.Messages)-1].Content
				if !strings.Contains(tail[len(tail)-1].Text, "intent") {
					t.Fatal("missing handoff instruction")
				}
			}
			r := dsResponse{Stop: "end_turn", Content: []dsBlock{dsText("not JSON")}}
			switch count {
			case 1:
				if p.MaxTokens != 4096 {
					t.Fatal(p.MaxTokens)
				}
				r.Stop = "max_tokens"
			case 2:
				if p.MaxTokens != 8192 {
					t.Fatal(p.MaxTokens)
				}
			case 3:
				r.Content = []dsBlock{{Type: "thinking", Thinking: "hidden"}, dsText(`{"intent":`), dsText(`"keep goal"}`)}
			case 4:
				r.Content = []dsBlock{dsText(`{"blocks_to_remove":["B1"]}`)}
			case 5:
				r.Content = []dsBlock{dsText(`{"blocks_to_remove":["B2"],"summary":"bad"}`)}
			case 6:
				r.Content = []dsBlock{dsText(selectionReply)}
			default:
				t.Fatal("unexpected retry")
			}
			raw, _ := json.Marshal(r)
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
		})}
		hook := providerCompactHook(Config{AutoCompactLimit: 1, Model: "flash"}, nil, nil, &dsModel{client: client, endpoint: "https://fixture.invalid/messages"})
		applied := 0
		hook(t.Context(), in, &modelcontext.Usage{TotalTokens: 300}, func(summary string, remove []history.Seq) error {
			applied++
			if count != 6 || summary != "saved" || len(remove) != 1 || remove[0] != 1 {
				t.Fatal("unsafe handoff")
			}
			return nil
		})
		if applied != 1 || count != 6 {
			t.Fatalf("calls=%d applies=%d", count, applied)
		}
	})
}

func TestCompactionFailureDefersOnlyTransientErrors(t *testing.T) {
	blocked := fmt.Errorf("dial denied: %w", errModelNetworkDenied)
	for _, tc := range []struct {
		name           string
		err            error
		deferOnFailure bool
		phase          string
		want           bool
	}{
		{"network policy", blocked, true, "intent", false},
		{"ordinary", errors.New("provider failed"), true, "selection", true},
		{"nothing to compact", compact.ErrNothingToCompact, true, "intent", false},
		{"manual", errors.New("provider failed"), false, "intent", false},
		{"apply phase", errors.New("provider failed"), true, "apply", false},
		{"success", nil, true, "intent", false},
	} {
		if got := deferCompactionOnFailure(tc.err, tc.deferOnFailure, tc.phase); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}
