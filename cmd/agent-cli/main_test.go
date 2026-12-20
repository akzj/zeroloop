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

	"github.com/akzj/zeroloop/internal/agentcli"
	"github.com/akzj/zeroloop/internal/cliconfig"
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
	config := `[responses]
remote_store_responses = true
model = "fixture-model"
base_url = "https://fixture.example.test/v1"
api_key_env = "FIXTURE_KEY"
`
	if err := os.WriteFile(filepath.Join(configDir, "config.toml"), []byte(config), 0600); err != nil {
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
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	var stdout, stderr bytes.Buffer
	runPrompt := func(prompt string) {
		t.Helper()
		args := []string{"-dir", dir, "-prompt", prompt}
		factory := clientFactories{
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
	if got := strings.TrimSpace(stdout.String()); got != "bash-ok" {
		t.Fatalf("stdout = %q", got)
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
	if len(request.Tools) != 2 || request.Tools[0].Name != "run_bash" || !request.Tools[0].Async ||
		request.Tools[1].Name != "wait" || request.Tools[1].Async {
		return nil, fmt.Errorf("incorrect async and wait declarations: %+v", request.Tools)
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
		args, _ := json.Marshal(agentcli.BashRequest{Command: command})
		call := functionCall("run_bash", "bash_1", string(args))
		call["async"] = true
		return call, nil
	case 2:
		if len(request.Input) != 1 || request.Input[0].Role != "developer" {
			return nil, fmt.Errorf("missing continuation while command runs: %+v", request.Input)
		}
		if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0600); err != nil {
			return nil, err
		}
		return functionCall("wait", "wait_1", "{}"), nil
	case 3:
		if len(request.Input) != 2 || request.Input[0].CallID != "bash_1" || request.Input[1].CallID != "wait_1" {
			return nil, fmt.Errorf("result must precede wait acknowledgement: %+v", request.Input)
		}
		var result agentcli.BashResult
		if err := json.Unmarshal([]byte(request.Input[0].Output), &result); err != nil {
			return nil, err
		}
		if result.Stdout != "bash-ok:unset" || result.Stderr != "stderr-ok" || result.ExitCode == nil || *result.ExitCode != 0 {
			return nil, fmt.Errorf("bad Bash result: %+v", result)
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

func functionCall(name, id, arguments string) map[string]any {
	return map[string]any{
		"type": "function_call", "id": "fc_" + id, "name": name, "call_id": id,
		"arguments": arguments, "status": "completed",
	}
}
