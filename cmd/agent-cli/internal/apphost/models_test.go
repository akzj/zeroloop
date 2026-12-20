package apphost

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/chatcompletions"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/cliconfig"
	"github.com/akzj/zeroloop/modelcontext"
	"github.com/akzj/zeroloop/openairesponses"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/option"
)

func TestModelRequestFromProfile(t *testing.T) {
	tests := []struct {
		provider string
		effort   string
	}{
		{provider: "responses", effort: "xhigh"},
		{provider: "responses", effort: "none"},
		{provider: "responses"},
		{provider: "chat", effort: "max"},
		{provider: "chat"},
	}
	for _, tt := range tests {
		t.Run(tt.provider+"/"+tt.effort, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.yaml")
			config := "llms:\n  - id: fixture\n    model: fixture-model\n    provider: " + tt.provider + "\n"
			if tt.effort != "" {
				config += "    reasoning_effort: " + tt.effort + "\n"
			}
			if err := os.WriteFile(path, []byte(config), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := cliconfig.Read(path)
			if err != nil {
				t.Fatal(err)
			}
			wire := make(chan map[string]json.RawMessage, 1)
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				wire <- body
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/responses":
					_, _ = w.Write([]byte(`{"id":"response_1","status":"completed","output":[{"type":"function_call","call_id":"wait_1","name":"wait","arguments":"{}"}]}`))
				case "/chat/completions":
					_, _ = w.Write([]byte(`{"choices":[{"message":{"tool_calls":[{"id":"wait_1","type":"function","function":{"name":"wait","arguments":"{}"}}]}}]}`))
				default:
					t.Errorf("unexpected API path %s", r.URL.Path)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			defer server.Close()
			client := openai.NewClient(option.WithBaseURL(server.URL+"/"), option.WithAPIKey("fixture"),
				option.WithHTTPClient(server.Client()), option.WithMaxRetries(0))
			router, _, err := BuildRouter(cfg, "", ClientFactories{
				Responses: func(cliconfig.Responses) (openairesponses.Client, error) { return &client.Responses, nil },
				Chat:      func(cliconfig.Chat) (chatcompletions.Client, error) { return &client.Chat.Completions, nil },
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := router.Generate(t.Context(), zeroloop.ModelInput{
				History: modelcontext.Snapshot(nil, zeroloop.AgentRef{}, 0),
			}); err != nil {
				t.Fatal(err)
			}
			body := <-wire
			instructions, continuation := body["instructions"], body["input"]
			if tt.provider == "chat" {
				instructions, continuation = body["messages"], body["messages"]
			}
			for _, content := range []struct {
				name string
				data []byte
				want string
			}{
				{"instructions", instructions, Instructions},
				{"continuation", continuation, Continuation},
				{"send_to description", body["tools"], SendToToolDesc},
				{"wait description", body["tools"], waitToolDesc},
				{"bash description", body["tools"], bashToolDesc},
				{"read_job description", body["tools"], readJobToolDesc},
			} {
				var value any
				if err := json.Unmarshal(content.data, &value); err != nil || !containsPrompt(value, content.want) {
					t.Fatalf("%s request is missing the shared %s", tt.provider, content.name)
				}
			}
			if tt.provider == "chat" {
				var messages []struct{ Role, Content string }
				if err := json.Unmarshal(body["messages"], &messages); err != nil || len(messages) != 2 ||
					messages[0].Role != "system" || messages[1].Role != "developer" || messages[1].Content != Continuation {
					t.Fatalf("empty Chat history should only get system and host guidance: %s", body["messages"])
				}
			}
			field := "reasoning_effort"
			if tt.provider == "responses" {
				field = "reasoning"
			}
			if tt.effort == "" {
				if raw, ok := body[field]; ok {
					t.Fatalf("unset %s was sent: %s", field, raw)
				}
				return
			}
			var got string
			if tt.provider == "responses" {
				var reasoning struct{ Effort string }
				if err := json.Unmarshal(body[field], &reasoning); err != nil {
					t.Fatal(err)
				}
				got = reasoning.Effort
			} else if err := json.Unmarshal(body[field], &got); err != nil {
				t.Fatal(err)
			}
			if got != tt.effort {
				t.Fatalf("reasoning effort = %q, want %q", got, tt.effort)
			}
		})
	}
}

func containsPrompt(value any, prompt string) bool {
	switch value := value.(type) {
	case string:
		return strings.Contains(value, prompt)
	case []any:
		for _, item := range value {
			if containsPrompt(item, prompt) {
				return true
			}
		}
	case map[string]any:
		for _, item := range value {
			if containsPrompt(item, prompt) {
				return true
			}
		}
	}
	return false
}
