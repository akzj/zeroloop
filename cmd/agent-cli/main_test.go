package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/apphost"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/cliconfig"
	"github.com/akzj/zeroloop/openairesponses"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
)

func TestCLIExecutesBashAndResumesWaitingConversation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("OPENAI_API_KEY", "test-only-secret")
	t.Setenv("XDG_CONFIG_HOME", dir)
	configDir := filepath.Join(dir, "zeroloop")
	if err := os.Mkdir(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	config := `responses:
  remote_store_responses: true
  model: fixture-model
  base_url: https://fixture.example.test/v1
  api_key_env: FIXTURE_KEY
`
	if err := os.WriteFile(filepath.Join(configDir, "config.yaml"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" || r.Method != http.MethodPost {
			http.Error(w, "unexpected endpoint", http.StatusBadRequest)
			return
		}
		var request responseRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		step := calls.Add(1)
		output, err := scriptedResponse(dir, step, request)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(map[string]any{
			"id": fmt.Sprintf("resp_%d", step), "status": "completed", "output": []any{output},
		})
	}))
	defer server.Close()
	client := openai.NewClient(
		option.WithBaseURL(server.URL+"/v1"), option.WithAPIKey("mock"),
		option.WithHTTPClient(server.Client()), option.WithMaxRetries(0),
	)
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	runPrompt := func(prompt string) {
		t.Helper()
		args := []string{"-dir", dir, "-prompt", prompt, "-bash-sync-wait", "0"}
		factory := apphost.ClientFactories{
			Responses: func(config cliconfig.Responses) (openairesponses.Client, error) {
				if config.APIKeyEnv != "FIXTURE_KEY" || config.BaseURL != "https://fixture.example.test/v1" {
					return nil, fmt.Errorf("unexpected CLI config: %+v", config)
				}
				return &client.Responses, nil
			},
		}
		if err := run(ctx, args, strings.NewReader(""), &stdout, &stderr, false, factory); err != nil {
			t.Fatalf("run failed: %v; stderr: %s", err, &stderr)
		}
	}
	runPrompt("Run the test command.")
	if !strings.Contains(stdout.String(), "bash-ok") {
		t.Fatalf("stdout = %q", stdout.String())
	}
	if got := calls.Load(); got != 4 {
		t.Fatalf("first CLI run sent %d requests, want 4", got)
	}
	runPrompt("Resume from disk.")
	if got := calls.Load(); got != 5 {
		t.Fatalf("expected one resumed request, got %d total", got)
	}
}

type responseRequest struct {
	Model    string `json:"model"`
	Previous string `json:"previous_response_id"`
	Input    []struct {
		Type    string          `json:"type"`
		Role    string          `json:"role"`
		CallID  string          `json:"call_id"`
		Output  string          `json:"output"`
		Content json.RawMessage `json:"content"`
	} `json:"input"`
	Tools []struct {
		Name  string `json:"name"`
		Async bool   `json:"async"`
	} `json:"tools"`
}

func scriptedResponse(dir string, step int32, request responseRequest) (map[string]any, error) {
	if request.Model != "fixture-model" {
		return nil, fmt.Errorf("model = %q, want configured model", request.Model)
	}
	if err := checkTools(request.Tools); err != nil {
		return nil, err
	}
	previous := ""
	if step > 1 {
		previous = fmt.Sprintf("resp_%d", step-1)
	}
	if request.Previous != previous {
		return nil, fmt.Errorf("previous response = %q, want %q", request.Previous, previous)
	}
	switch step {
	case 1:
		if len(request.Input) != 1 || request.Input[0].Role != "user" {
			return nil, fmt.Errorf("missing initial user message: %+v", request.Input)
		}
		command := "while [ ! -f release ]; do sleep 0.01; done; printf 'bash-ok:%s' \"${OPENAI_API_KEY:-unset}\"; printf 'stderr-ok' >&2"
		args, _ := json.Marshal(agentcli.BashRequest{Name: "fixture-run", Command: command})
		call := functionCall("run_bash", "bash_1", string(args))
		call["async"] = true
		return call, nil
	case 2:
		if len(request.Input) != 1 || request.Input[0].CallID != "bash_1" {
			return nil, fmt.Errorf("expected immediate job acceptance: %+v", request.Input)
		}
		var accepted agentcli.JobAccepted
		if err := json.Unmarshal([]byte(request.Input[0].Output), &accepted); err != nil {
			return nil, err
		}
		if accepted.JobID == "" || accepted.Name != "fixture-run" || accepted.Status != agentcli.JobRunning || !accepted.Async {
			return nil, fmt.Errorf("bad acceptance: %+v", accepted)
		}
		go func() {
			time.Sleep(20 * time.Millisecond)
			_ = os.WriteFile(filepath.Join(dir, "release"), nil, 0600)
		}()
		return functionCall("wait", "wait_1", "{}"), nil
	case 3:
		if len(request.Input) != 2 || request.Input[0].Role != "user" || request.Input[1].CallID != "wait_1" {
			return nil, fmt.Errorf("job finished and wait ack have incorrect format: %+v", request.Input)
		}
		var finished agentcli.JobFinishedEvent
		if err := json.Unmarshal(request.Input[0].Content, &finished); err != nil {
			// Content may be a string JSON or array of content parts depending on encoder.
			var text string
			if err := json.Unmarshal(request.Input[0].Content, &text); err == nil {
				if err := json.Unmarshal([]byte(text), &finished); err != nil {
					return nil, fmt.Errorf("decode finished event text: %w (%s)", err, text)
				}
			} else {
				var parts []struct {
					Type string `json:"type"`
					Text string `json:"text"`
				}
				if err := json.Unmarshal(request.Input[0].Content, &parts); err != nil {
					return nil, fmt.Errorf("decode finished content: %w (%s)", err, request.Input[0].Content)
				}
				if len(parts) == 0 {
					return nil, fmt.Errorf("empty finished content")
				}
				if err := json.Unmarshal([]byte(parts[0].Text), &finished); err != nil {
					return nil, err
				}
			}
		}
		if finished.Type != "job_finished" || finished.Status != agentcli.JobStopped || finished.ExitCode == nil || *finished.ExitCode != 0 {
			return nil, fmt.Errorf("bad finished event: %+v", finished)
		}
		return map[string]any{
			"type": "message", "id": "assistant_1", "status": "completed", "role": "assistant",
			"content": []any{map[string]any{"type": "output_text", "text": "bash-ok", "annotations": []any{}}},
		}, nil
	case 4:
		if len(request.Input) != 1 || request.Input[0].Role != "developer" {
			return nil, fmt.Errorf("text-only response did not continue: %+v", request.Input)
		}
		return functionCall("wait", "wait_2", "{}"), nil
	case 5:
		if len(request.Input) != 2 || request.Input[0].Role != "user" || request.Input[1].CallID != "wait_2" {
			return nil, fmt.Errorf("restart did not continue the saved wait: %+v", request.Input)
		}
		return functionCall("wait", "wait_3", "{}"), nil
	default:
		return nil, fmt.Errorf("unexpected request %d", step)
	}
}

func checkTools(tools []struct {
	Name  string `json:"name"`
	Async bool   `json:"async"`
}) error {
	if len(tools) != 5 {
		return fmt.Errorf("tool count = %d, want 5: %+v", len(tools), tools)
	}
	want := []struct {
		name  string
		async bool
	}{
		{"run_bash", true},
		{"list_jobs", false},
		{"read_job", false},
		{"send_to", false},
		{"wait", false},
	}
	for i, tool := range tools {
		if tool.Name != want[i].name || tool.Async != want[i].async {
			return fmt.Errorf("tool[%d]=%+v, want %+v", i, tool, want[i])
		}
	}
	return nil
}

func functionCall(name, id, arguments string) map[string]any {
	return map[string]any{
		"type": "function_call", "id": "fc_" + id, "name": name, "call_id": id,
		"arguments": arguments, "status": "completed",
	}
}
