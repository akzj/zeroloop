package apphost

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/chatcompletions"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/cliconfig"
	"github.com/akzj/zeroloop/compact"
	"github.com/openai/openai-go/v4"
)

func TestManualCompactLetsModelReplaceLatestTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(path, []byte("provider: chat\nchat:\n  model: test\n"), 0600); err != nil {
		t.Fatal(err)
	}
	requests := make(chan string, 2)
	phases := 0
	client := compactChatClient(func(ctx context.Context, req openai.ChatCompletionNewParams) (*openai.ChatCompletion, error) {
		var raw string
		if len(req.Tools) == 0 {
			phases++
			switch phases {
			case 1:
				raw = `{"choices":[{"message":{"content":"{\"keep_from\":\"none\",\"intent\":\"summarize the latest turn\"}"}}]}`
			case 2:
				raw = `{"choices":[{"message":{"content":"manual working memory"}}]}`
			default:
				return nil, errors.New("compaction should not call the model again without new history")
			}
		} else {
			replay, err := json.Marshal(req.Messages)
			if err != nil {
				return nil, err
			}
			select {
			case requests <- string(replay):
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			raw = `{"choices":[{"message":{"tool_calls":[{"id":"w1","type":"function","function":{"name":"wait","arguments":"{}"}}]}}]}`
		}
		var reply openai.ChatCompletion
		return &reply, json.Unmarshal([]byte(raw), &reply)
	})
	app, err := Open(ctx, Options{Dir: dir, ConfigPath: path, Clients: ClientFactories{
		Chat: func(cliconfig.Chat) (chatcompletions.Client, error) { return client, nil },
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = app.Close(context.Background()) }()
	run := func(text string) string {
		t.Helper()
		if err := app.Send(ctx, text); err != nil {
			t.Fatal(err)
		}
		if _, err := app.RunToIdle(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case req := <-requests:
			return req
		case <-ctx.Done():
			t.Fatal("model request not observed")
			return ""
		}
	}
	ref := app.Active()
	run("manual original user message")
	if err := app.Engine.ApplyActiveContext(ctx, ref, "invalid future cut", 4); !errors.Is(err, zeroloop.ErrInvalid) {
		t.Fatalf("cursor must not skip future entries: %v", err)
	}
	result, err := app.Compact(ctx, ref)
	if err != nil || result.ContextFrom != 3 || result.Details.RequestedKeepFrom != "none" {
		t.Fatalf("manual compact did not replace the only turn: %+v, %v", result, err)
	}
	if _, err := app.Compact(ctx, ref); !errors.Is(err, compact.ErrNothingToCompact) || phases != 2 {
		t.Fatalf("empty suffix should not trigger another compaction: phases=%d, %v", phases, err)
	}
	replayed := run("next user message")
	if strings.Contains(replayed, "manual original user message") || !strings.Contains(replayed, "manual working memory") ||
		!strings.Contains(replayed, "next user message") {
		t.Fatalf("next request should see memory plus newly appended history: %s", replayed)
	}
	log, err := app.HistoryView(ctx)
	if err != nil || len(log) == 0 || log[0].Text != "manual original user message" {
		t.Fatalf("original transcript not preserved: %+v, %v", log, err)
	}
}
