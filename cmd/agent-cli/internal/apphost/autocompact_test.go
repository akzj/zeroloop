package apphost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/chatcompletions"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/cliconfig"
	"github.com/akzj/zeroloop/modelcontext"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
)

func TestAutoCompactThreshold(t *testing.T) {
	for _, window := range []int64{200_000, 272_000, 350_000, 512_000, 1_000_000} {
		for _, offset := range []int64{-1, 0, 1} {
			usage := &modelcontext.Usage{TotalTokens: window + offset}
			if got := shouldAutoCompact(window, usage); got != (offset >= 0) {
				t.Errorf("window=%d usage=%d: triggered=%v", window, usage.TotalTokens, got)
			}
		}
	}
	if shouldAutoCompact(0, &modelcontext.Usage{TotalTokens: 1_000_000}) || shouldAutoCompact(272_000, nil) {
		t.Fatal("disabled or unmeasured context must not trigger")
	}
	if !shouldAutoCompact(272_000, &modelcontext.Usage{InputTokens: 270_000, OutputTokens: 2_000}) {
		t.Fatal("provider input and output should work without an explicit total")
	}
}

type compactChatClient func(context.Context, openai.ChatCompletionNewParams) (*openai.ChatCompletion, error)

func (f compactChatClient) New(ctx context.Context, params openai.ChatCompletionNewParams, _ ...option.RequestOption) (*openai.ChatCompletion, error) {
	return f(ctx, params)
}

func TestAutoCompactDuringAgentRun(t *testing.T) {
	for _, succeeds := range []bool{true, false} {
		t.Run(fmt.Sprintf("success=%t", succeeds), func(t *testing.T) {
			dir := t.TempDir()
			configPath := filepath.Join(dir, "config.yaml")
			if err := os.WriteFile(configPath, []byte(`provider: chat
chat:
  model: test
  context_window_tokens: 1000000
  compact_window_tokens: 1000000
  compact_windows: [200000, 350000, 1000000]
`), 0600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			atIntent := make(chan struct{})
			release := make(chan struct{})
			var calls, phases int
			var resumed string
			client := compactChatClient(func(ctx context.Context, params openai.ChatCompletionNewParams) (*openai.ChatCompletion, error) {
				raw := `{"model":"test","choices":[{"message":{"content":"continue the task"}}]}`
				if len(params.Tools) == 0 {
					phases++
					if phases == 1 {
						close(atIntent)
						select {
						case <-ctx.Done():
							return nil, ctx.Err()
						case <-release:
						}
						if !succeeds {
							return nil, errors.New("compactor unavailable")
						}
						raw = `{"choices":[{"message":{"content":"{\"keep_from\":\"none\",\"intent\":\"summarize the ongoing turn\"}"}}]}`
					} else {
						raw = `{"choices":[{"message":{"content":"saved working memory"}}]}`
					}
				} else {
					calls++
					if calls == 1 {
						raw = `{"model":"test","usage":{"total_tokens":200000},"choices":[{"message":{"content":"continue the task"}}]}`
					} else {
						payload, err := json.Marshal(params.Messages)
						if err != nil {
							return nil, err
						}
						resumed = string(payload)
						raw = `{"model":"test","choices":[{"message":{"tool_calls":[{"id":"wait1","type":"function","function":{"name":"wait","arguments":"{}"}}]}}]}`
					}
				}
				var response openai.ChatCompletion
				return &response, json.Unmarshal([]byte(raw), &response)
			})
			app, err := Open(ctx, Options{Dir: dir, ConfigPath: configPath, Clients: ClientFactories{
				Chat: func(cliconfig.Chat) (chatcompletions.Client, error) { return client, nil },
			}})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = app.Close(context.Background()) })
			ref := app.Active()
			if err := app.SetCompactWindow(ref, 200_000); err != nil {
				t.Fatal(err)
			}
			cards := app.AgentCards(ctx)
			if len(cards) != 1 || cards[0].ContextWindow != 1_000_000 || cards[0].CompactWindow != 200_000 {
				t.Fatalf("expected 200K effective limit on 1M model, got %+v", cards)
			}
			bus, unsubscribe := app.Bus.Subscribe(32)
			defer unsubscribe()
			if err := app.Send(ctx, "full original user text"); err != nil {
				t.Fatal(err)
			}
			select {
			case <-atIntent:
			case <-ctx.Done():
				t.Fatal("automatic compaction did not start")
			}
			status, err := app.AgentStatus(ctx, ref)
			if err != nil || status["compacting"] != true {
				t.Fatalf("status during compaction = %v, %v", status, err)
			}
			if err := app.Send(ctx, "can't send yet"); !errors.Is(err, errCompacting) {
				t.Fatalf("send during compaction = %v", err)
			}
			close(release)
			// Observe run.done through the bus so the model fixture's writes
			// are read only after the finished run has been synchronized.
			if _, err := app.RunToIdle(ctx); err != nil {
				t.Fatal(err)
			}
			var completed string
			for ev := range bus {
				if ev.Name == "run.done" {
					break
				}
				if ev.Name == "compact.done" || ev.Name == "compact.failed" {
					completed = ev.Name
				}
			}
			cp, err := app.Store.Load(ctx, ref)
			if err != nil {
				t.Fatal(err)
			}
			if calls != 2 || app.isCompacting(ref) || cp.Checkpoint.HistoryThrough != 3 {
				t.Fatalf("calls=%d, checkpoint=%+v", calls, cp.Checkpoint)
			}
			if succeeds {
				if phases != 2 || completed != "compact.done" || cp.Checkpoint.ContextFrom != 3 ||
					!strings.Contains(resumed, "saved working memory") || strings.Contains(resumed, "full original user text") ||
					strings.Contains(resumed, "continue the task") {
					t.Fatalf("phases=%d completed=%q context_from=%d replay=%s", phases, completed, cp.Checkpoint.ContextFrom, resumed)
				}
			} else if phases != 1 || completed != "compact.failed" || cp.Checkpoint.ContextFrom != 0 ||
				!strings.Contains(resumed, "full original user text") {
				t.Fatalf("failed compact changed replay: %s", resumed)
			}
			cards = app.AgentCards(ctx)
			if len(cards) != 1 || cards[0].Status == nil || cards[0].Status.ContextFrom != cp.Checkpoint.ContextFrom {
				t.Fatalf("agent cards should report the committed context boundary: %+v", cards)
			}
			if cards[0].Status.ContextUsage != nil {
				t.Fatalf("agent cards should not report old usage after a call that returned none: %+v", cards[0].Status.ContextUsage)
			}
			history, err := app.HistoryView(ctx)
			if err != nil || len(history) == 0 || history[0].Text != "full original user text" {
				t.Fatalf("original transcript not preserved: %+v, %v", history, err)
			}
			if err := app.SetCompactWindow(ref, 350_000); err != nil {
				t.Fatal(err)
			}
			meta, err := LoadSessionMeta(app.MetaPath)
			if err != nil || meta.Agents[string(ref.AgentID)].CompactWindow == nil ||
				*meta.Agents[string(ref.AgentID)].CompactWindow != 350_000 {
				t.Fatalf("tier not persisted: %+v, %v", meta, err)
			}
			if err := app.SetCompactWindow(ref, 351_000); err == nil {
				t.Fatal("accepted a tier not configured for this model")
			}
			if state, _ := app.Engine.Status(ctx, ref); state.State != zeroloop.Waiting {
				t.Fatalf("final state = %s", state.State)
			}
		})
	}
}
