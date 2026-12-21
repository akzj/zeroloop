package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func testCA(t *testing.T, s *httptest.Server) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "model-ca.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func configArgs(t *testing.T, cfg configFile) []string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "worker.json")
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	return []string{"-config", path}
}

func writeModelReply(w http.ResponseWriter, provider, text, name string, sequence int32) {
	w.Header().Set("Content-Type", "application/json")
	id := fmt.Sprintf("call_%d", sequence)
	if provider == "chat" {
		fmt.Fprintf(w, `{"id":"completion","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":%q,"tool_calls":[{"type":"function","id":%q,"function":{"name":%q,"arguments":"{}"}}]}}]}`, text, id, name)
		return
	}
	fmt.Fprintf(w, `{"id":"resp_fixture","object":"response","status":"completed","background":false,"output":[{"id":"msg_fixture","type":"message","status":"completed","role":"assistant","content":[{"type":"output_text","text":%q,"annotations":[]}]},{"type":"function_call","id":"fc_fixture","call_id":%q,"name":%q,"arguments":"{}","status":"completed"}]}`, text, id, name)
}

func TestInferenceWorkerDirectTLSAndContextIsolation(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "https://ambient.invalid/v1")
	t.Setenv("OPENAI_API_KEY", "ambient-credential-not-for-this-model")
	t.Setenv("OPENAI_CUSTOM_HEADERS", "X-Ambient: not-for-this-model")
	t.Setenv("OPENAI_ORG_ID", "not-for-this-model")
	t.Setenv("ZEROLOOP_INFERENCE_TOKEN", "legacy-credential-not-for-this-model")
	t.Setenv("ZEROLOOP_TEST_DIRECT_MODEL_KEY", "fixture-direct-model-key")
	for _, provider := range []string{"chat", "responses"} {
		t.Run(provider, func(t *testing.T) {
			var calls atomic.Int32
			s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path, auth := "/direct/v1/chat/completions", "Bearer fixture-direct-model-key"
				if provider == "responses" {
					path, auth = "/direct/v1/responses", ""
				}
				if r.Method != "POST" || r.URL.Path != path || r.Header.Get("Authorization") != auth || r.Header.Get("X-Ambient") != "" || r.Header.Get("OpenAI-Organization") != "" {
					t.Error("model request did not use only the explicit endpoint and credential")
					http.Error(w, "fixture", 400)
					return
				}
				var body struct {
					Model    string          `json:"model"`
					Messages json.RawMessage `json:"messages"`
					Input    json.RawMessage `json:"input"`
					Tools    []struct {
						Name     string `json:"name"`
						Function struct {
							Name string `json:"name"`
						} `json:"function"`
					} `json:"tools"`
					Store *bool `json:"store"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Model != "fixture" || len(body.Tools) != 1 {
					t.Errorf("invalid model request: %v", err)
					http.Error(w, "fixture", 400)
					return
				}
				msgs := body.Messages
				if provider == "chat" {
					if body.Tools[0].Function.Name != "wait" {
						t.Error("unexpected chat tool")
					}
				} else {
					msgs = body.Input
					if body.Tools[0].Name != "wait" || body.Store == nil || *body.Store {
						t.Error("unexpected Responses tool or provider storage")
					}
				}
				contains := func(mark string) bool { return bytes.Contains(msgs, []byte(mark)) }
				n := calls.Add(1)
				switch n {
				case 1:
					if !contains("alpha-private-marker") || contains("beta-private-marker") {
						t.Error("first agent missed its input")
					}
				case 2:
					if contains("alpha-private-marker") || !contains("beta-private-marker") {
						t.Error("cross-workspace history leaked to same-named agent")
					}
				case 3:
					if contains("alpha-private-marker") || contains("beta-private-marker") || !contains("other-agent-marker") {
						t.Error("cross-agent history leaked within workspace")
					}
				case 4:
					if !contains("alpha-private-marker") || !contains("alpha-followup-marker") || !contains("reply-1") || contains("beta-private-marker") || contains("other-agent-marker") {
						t.Error("first agent did not resume its own context")
					}
				default:
					t.Error("unexpected model retry")
					http.Error(w, "fixture", 400)
					return
				}
				writeModelReply(w, provider, fmt.Sprintf("reply-%d", n), "wait", n)
			}))
			defer s.Close()
			cfg := configFile{Provider: provider, BaseURL: s.URL + "/direct/v1", Model: "fixture", CAFile: testCA(t, s), TimeoutSeconds: 3}
			if provider == "chat" {
				cfg.APIKeyEnv = "ZEROLOOP_TEST_DIRECT_MODEL_KEY"
			}
			args := configArgs(t, cfg)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			in := strings.NewReader(`{"workspace_id":"alpha","agent_id":"agent","text":"alpha-private-marker"}
{"workspace_id":"beta","agent_id":"agent","text":"beta-private-marker"}
{"workspace_id":"alpha","agent_id":"other","text":"other-agent-marker"}
{"workspace_id":"alpha","agent_id":"agent","text":"alpha-followup-marker"}
`)
			var out, log bytes.Buffer
			if code := run(ctx, args, in, &out, &log); code != 0 || log.Len() != 0 {
				t.Fatalf("worker infer failed: exit %d, %s", code, log.String())
			}
			want := `{"workspace_id":"alpha","agent_id":"agent","text":"reply-1"}
{"workspace_id":"beta","agent_id":"agent","text":"reply-2"}
{"workspace_id":"alpha","agent_id":"other","text":"reply-3"}
{"workspace_id":"alpha","agent_id":"agent","text":"reply-4"}
`
			if out.String() != want || calls.Load() != 4 {
				t.Fatalf("wrong reply stream or model call count: %q (%d calls)", out.String(), calls.Load())
			}
		})
	}
}

func TestInferenceWorkerFailsClosed(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/unexpected/chat/completions":
			writeModelReply(w, "chat", "do not deliver this text", "run_task", 1)
		case "/large/chat/completions":
			_, _ = io.WriteString(w, strings.Repeat("x", (1<<20)+1))
		case "/redirect/chat/completions":
			http.Redirect(w, r, "/never/chat/completions", http.StatusTemporaryRedirect)
		case "/no-wait/chat/completions":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"completion","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"do not deliver unfinished text"}}]}`)
		default:
			t.Error("unintended model request")
			http.Error(w, "private upstream detail", 500)
		}
	}))
	defer s.Close()
	ca := testCA(t, s)
	t.Setenv("ZEROLOOP_TEST_EMPTY_MODEL_KEY", "")
	for _, tc := range []struct {
		name, base, key string
		count           int32
	}{
		{"missing key", s.URL + "/unexpected", "ZEROLOOP_TEST_EMPTY_MODEL_KEY", 0},
		{"plaintext", strings.Replace(s.URL, "https:", "http:", 1) + "/unexpected", "", 0},
		{"undeclared tool", s.URL + "/unexpected", "", 1},
		{"oversized reply", s.URL + "/large", "", 1},
		{"redirect", s.URL + "/redirect", "", 1},
		{"no wait", s.URL + "/no-wait", "", 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := calls.Load()
			args := configArgs(t, configFile{Provider: "chat", BaseURL: tc.base, Model: "fixture", CAFile: ca, APIKeyEnv: tc.key, TimeoutSeconds: 3})
			var out, log bytes.Buffer
			in := strings.NewReader("{\"workspace_id\":\"x\",\"agent_id\":\"y\",\"text\":\"secret prompt marker\"}\n")
			code := run(t.Context(), args, in, &out, &log)
			if code != 1 || out.Len() != 0 || log.Len() == 0 || strings.Contains(log.String(), "secret prompt marker") || strings.Contains(log.String(), "private upstream detail") || calls.Load()-before != tc.count {
				t.Fatalf("worker did not fail closed: exit=%d calls=%d expected=%d, output=%t", code, calls.Load()-before, tc.count, out.Len() != 0)
			}
		})
	}
}
