package apphost

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/chatcompletions"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/cliconfig"
	"github.com/openai/openai-go/v4"
)

func TestRemoteTaskThroughAgentAndJobs(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix fixture")
	}
	dir := t.TempDir()
	config := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(config, []byte("provider: chat\nchat:\n  model: worker-fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Substitute only the SSH transport. Check the fixed remote command and
	// request; no local or remote unrestricted shell is part of this fixture.
	script := `#!/bin/sh
for arg do last=$arg; done
[ "$last" = zeroloop-worker-v1 ] || exit 21
[ "$(/bin/cat)" = '{"version":1,"task":"check"}' ] || exit 22
printf '%s\n' '{"version":1,"stdout":"remote ok","exit_code":0,"truncated":true}'
`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	calls := 0
	client := compactChatClient(func(_ context.Context, params openai.ChatCompletionNewParams) (*openai.ChatCompletion, error) {
		calls++
		wire, _ := json.Marshal(params.Messages)
		tools, _ := json.Marshal(params.Tools)
		if !strings.Contains(string(tools), `"name":"run_task"`) || strings.Contains(string(tools), `"name":"run_bash"`) || !strings.Contains(string(tools), `"enum":["check"]`) {
			t.Errorf("wrong worker tool specification: %s", tools)
		}
		tool, payload := "wait", `{}`
		switch calls {
		case 1:
			tool, payload = "run_bash", `{"name":"must not run","command":"printf not allowed"}`
		case 2:
			if !strings.Contains(string(wire), "local Bash is disabled") {
				t.Error("host did not reject local Bash")
			}
			tool, payload = "run_task", `{"task":"check"}`
		case 3:
			if !strings.Contains(string(wire), "remote ok") {
				t.Error("model did not receive worker output")
			}
		}
		data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"message": map[string]any{"tool_calls": []any{map[string]any{"id": tool, "type": "function", "function": map[string]string{"name": tool, "arguments": payload}}}}}}})
		var out openai.ChatCompletion
		return &out, json.Unmarshal(data, &out)
	})
	a, err := Open(ctx, Options{Dir: dir, ConfigPath: config, WorkerTarget: "fixture", WorkerTasks: []string{"check"}, SyncWait: time.Second, Clients: ClientFactories{Chat: func(cliconfig.Chat) (chatcompletions.Client, error) { return client, nil }}})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close(context.Background())
	if err := a.Send(ctx, "run the registered check"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.RunToIdle(ctx); err != nil {
		t.Fatal(err)
	}
	jobs := a.Host.JobsFor(a.Active().WorkspaceID).ListJobs()
	if len(jobs) != 1 || jobs[0].Name != "check" || !jobs[0].Truncated || jobs[0].ExitCode == nil || *jobs[0].ExitCode != 0 {
		t.Fatalf("unexpected jobs: %+v", jobs)
	}
	history, err := a.HistoryView(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(history, func(row HistoryItem) bool { return row.Tool == "run_task" && row.Sync && row.JobID == jobs[0].JobID }) {
		t.Fatalf("remote task missing from history: %+v", history)
	}
}
