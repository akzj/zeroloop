package workeragent

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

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
	agent, err := openairesponses.New(f, openairesponses.Options{Model: "fixture", WaitToolName: "wait", ContinuationInstruction: "continue", Tools: []openairesponses.Tool{{Name: "wait", Parameters: map[string]any{"type": "object"}}}})
	if err != nil {
		t.Fatal(err)
	}
	return autoCompact(cfg, f, agent)
}

func compactResponse(text string) string {
	return fmt.Sprintf(`{"id":"r","status":"completed","output":[{"type":"message","content":[{"type":"output_text","text":%q}]}]}`, text)
}

const intentReply = `{"intent":"remember"}`
const selectionReply = `{"blocks_to_remove":["1"],"summary":"saved"}`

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
	_, update, closeClient, err := directModel(Config{Model: "fixture", Provider: "responses", CAFile: ca, BaseURL: server.URL, Timeout: 10 * time.Millisecond, AutoCompactLimit: 1, CompactTimeout: 5 * time.Second})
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
				text := `{"blocks_to_remove":["1","2"],"summary":"invalid"}`
				switch calls {
				case 1:
					text = intentReply
				case 2:
					text = `{"blocks_to_remove":[1]}`
				case 3:
					text = `{"blocks_to_remove":["1","1"]}`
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
