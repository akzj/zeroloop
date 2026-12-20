package apphost

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/chatcompletions"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/cliconfig"
	"github.com/openai/openai-go/v4"
)

func TestAgentsCanRunIndependently(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	dir := t.TempDir()
	cfg := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfg, []byte("provider: chat\nchat:\n  model: fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const peers = 8
	texts := make([]string, peers)
	release := make([]chan struct{}, peers)
	for i := range peers {
		texts[i] = fmt.Sprintf("separate-test-task-%d", i)
		release[i] = make(chan struct{})
	}
	started := make(chan int, peers)
	client := compactChatClient(func(ctx context.Context, req openai.ChatCompletionNewParams) (*openai.ChatCompletion, error) {
		raw, err := json.Marshal(req.Messages)
		if err != nil {
			return nil, err
		}
		index := -1
		for i, text := range texts {
			if strings.Contains(string(raw), text) {
				if index != -1 {
					return nil, fmt.Errorf("request included another agent's input")
				}
				index = i
			}
		}
		if index == -1 {
			return nil, fmt.Errorf("no agent input")
		}
		select {
		case started <- index:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		select {
		case <-release[index]:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		var response openai.ChatCompletion
		return &response, json.Unmarshal([]byte(`{"choices":[{"message":{"tool_calls":[{"id":"wait1","type":"function","function":{"name":"wait","arguments":"{}"}}]}}]}`), &response)
	})
	a, err := Open(ctx, Options{Dir: dir, ConfigPath: cfg, Clients: ClientFactories{
		Chat: func(cliconfig.Chat) (chatcompletions.Client, error) { return client, nil },
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = a.Close(context.Background()) }()
	refs := make([]zeroloop.AgentRef, peers)
	for i := range peers {
		if i != 0 {
			if err := a.NewAgent(ctx, fmt.Sprintf("peer%d", i), "chat"); err != nil {
				t.Fatal(err)
			}
		}
		refs[i] = a.Active()
		if err := a.Send(ctx, texts[i]); err != nil {
			t.Fatal(err)
		}
	}
	seen := make(map[int]bool)
	for range peers {
		select {
		case index := <-started:
			if seen[index] {
				t.Fatalf("agent %d dispatched twice", index)
			}
			seen[index] = true
		case <-ctx.Done():
			t.Fatalf("only %d of %d agents started while their model calls were blocked", len(seen), peers)
		}
	}
	close(release[peers-1])
	if _, err := a.RunAgentToIdle(ctx, refs[peers-1]); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < peers-1; i++ {
		status, err := a.Engine.Status(ctx, refs[i])
		if err != nil || status.State != zeroloop.Running {
			t.Fatalf("agent %d should still be running: %+v, %v", i, status, err)
		}
		close(release[i])
	}
	for _, ref := range refs[:peers-1] {
		if _, err := a.RunAgentToIdle(ctx, ref); err != nil {
			t.Fatal(err)
		}
	}
}
