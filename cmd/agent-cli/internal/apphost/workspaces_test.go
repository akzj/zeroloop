package apphost

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/chatcompletions"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/cliconfig"
	"github.com/openai/openai-go/v4"
)

func TestWorkspaceMigrationAndSameNamedAgentIsolation(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(config, []byte(`default_llm: primary
llms:
  - id: primary
    provider: chat
    model: test-primary
  - id: secondary
    provider: chat
    model: test-secondary
`), 0600); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "agent.json")
	if err := SaveSessionMeta(SessionMetaPath(state), SessionMeta{
		ActiveAgent: "peer", Agents: map[string]SessionAgentMeta{"bash": {LLMID: "primary"}, "peer": {LLMID: "secondary"}},
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Second)
	defer cancel()
	client := compactChatClient(func(_ context.Context, params openai.ChatCompletionNewParams) (*openai.ChatCompletion, error) {
		var response openai.ChatCompletion
		return &response, json.Unmarshal([]byte(`{"choices":[{"message":{"tool_calls":[{"id":"wait","type":"function","function":{"name":"wait","arguments":"{}"}}]}}]}`), &response)
	})
	open := func() *App {
		a, err := Open(ctx, Options{Dir: dir, StatePath: state, ConfigPath: config, Clients: ClientFactories{
			Chat: func(cliconfig.Chat) (chatcompletions.Client, error) { return client, nil },
		}})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	a := open()
	defer func() { _ = a.Close(context.Background()) }()
	if ref := a.Active(); ref.WorkspaceID != DefaultWorkspace || ref.AgentID != "peer" {
		t.Fatalf("legacy selection lost: %+v", ref)
	}
	if err := a.SwitchAgent(ctx, "bash"); err != nil {
		t.Fatal(err)
	}
	local := a.Active()
	if err := a.Send(ctx, "local message"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RunToIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.NewWorkspace(ctx, "team"); err != nil {
		t.Fatal(err)
	}
	if err := a.NewAgent(ctx, "bash", "primary"); err != nil {
		t.Fatal(err)
	}
	team := a.Active()
	if team.AgentID != local.AgentID || team.WorkspaceID != "team" {
		t.Fatalf("wrong team ref: %+v", team)
	}
	if _, ok := a.resolvePeer(team.WorkspaceID, "peer"); ok {
		t.Fatal("team unexpectedly resolved an agent from local")
	}
	if err := a.NewAgent(ctx, "peer", "primary"); err != nil {
		t.Fatal(err)
	}
	localPeer := zeroloop.AgentRef{WorkspaceID: local.WorkspaceID, AgentID: "peer"}
	if a.agentLLMID(localPeer) != "secondary" || a.agentLLMID(a.Active()) != "primary" {
		t.Fatal("same-name agent model settings collided")
	}
	if err := a.SwitchAgent(ctx, "bash"); err != nil {
		t.Fatal(err)
	}
	if err := a.Send(ctx, "team message"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RunToIdle(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	a = open()
	if a.Active() != team {
		t.Fatalf("active workspace was not restored: %+v", a.Active())
	}
	for ref, want := range map[zeroloop.AgentRef]string{local: "local message", team: "team message"} {
		rows, err := a.HistoryViewFor(ctx, ref)
		if err != nil || len(rows) == 0 || rows[0].Text != want {
			t.Fatalf("history for %+v = %+v, %v", ref, rows, err)
		}
		for _, item := range rows {
			if item.Role == "user" && item.Text != want {
				t.Fatalf("foreign user message: %+v", item)
			}
		}
	}
}
