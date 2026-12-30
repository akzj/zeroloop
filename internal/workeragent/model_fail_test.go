package workeragent

import (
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

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/pkg/engine"
)

func TestSessionFailsClosedOnBadModel(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/unexpected/chat/completions":
			id := "call_1"
			fmt.Fprintf(w, `{"id":"c","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"x","tool_calls":[{"type":"function","id":%q,"function":{"name":"run_task","arguments":"{}"}}]}}]}`, id)
		case "/large/chat/completions":
			_, _ = io.WriteString(w, strings.Repeat("x", (1<<20)+1))
		case "/redirect/chat/completions":
			http.Redirect(w, r, "/never/chat/completions", http.StatusTemporaryRedirect)
		default:
			http.Error(w, "private upstream detail", 500)
		}
	}))
	defer s.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := calls.Load()
			cfg := Config{Provider: "chat", BaseURL: tc.base, Model: "fixture", CAFile: ca, APIKeyEnv: tc.key, Timeout: 3 * time.Second}
			sess, err := Open(t.Context(), cfg)
			if tc.name == "missing key" || tc.name == "plaintext" {
				if err == nil {
					t.Fatal("Open should fail")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer sess.Close(t.Context())
			_, turnErr := sess.testMessage(t.Context(), "x", "y", "secret prompt marker", centerpolicy.Subject{})
			if turnErr == nil || calls.Load()-before != tc.count {
				t.Fatalf("did not fail closed: err=%v calls=%d want=%d", turnErr, calls.Load()-before, tc.count)
			}
			if strings.Contains(fmt.Sprint(turnErr), "secret prompt marker") || strings.Contains(fmt.Sprint(turnErr), "private upstream detail") {
				t.Fatalf("leaked detail: %v", turnErr)
			}
		})
	}
}

func TestSessionRejectsAmbientSDKRouting(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "https://ambient.invalid/v1")
	t.Setenv("OPENAI_API_KEY", "ambient")
	t.Setenv("OPENAI_CUSTOM_HEADERS", "X-Ambient: leak")
	var saw atomic.Bool
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Ambient") != "" || r.Header.Get("Authorization") == "Bearer ambient" {
			t.Error("ambient SDK credentials leaked")
		}
		saw.Store(true)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"c","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"ok","tool_calls":[{"type":"function","id":"call_1","function":{"name":"wait","arguments":"{\"intent\":\"Wait for input\"}"}}]}}]}`)
	}))
	defer s.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZEROLOOP_TEST_DIRECT_MODEL_KEY", "fixture-direct-model-key")
	cfg := Config{
		Provider: "chat", BaseURL: s.URL + "/v1", Model: "fixture", CAFile: ca,
		APIKeyEnv: "ZEROLOOP_TEST_DIRECT_MODEL_KEY", Timeout: 5 * time.Second,
	}
	sess, err := Open(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(t.Context())
	got, err := sess.testMessage(t.Context(), "ws", "a", "hi", centerpolicy.Subject{})
	if err != nil || got != "ok" || !saw.Load() {
		raw, _ := json.Marshal(got)
		t.Fatalf("turn: %s %v", raw, err)
	}
}

func TestWaitWithoutTextParksAndNextEventRestarts(t *testing.T) {
	var calls atomic.Int32
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1)
		var body struct {
			Input json.RawMessage
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if n == 2 && !strings.Contains(string(body.Input), "next-event") {
			t.Error("the new event did not wake the Agent")
		}
		output := `{"type":"function_call","call_id":"early_wait","name":"wait","arguments":"{\"intent\":\"Wait for input\"}"}`
		if n == 2 {
			output = `{"type":"message","content":[{"type":"output_text","text":"你好"}]},{"type":"function_call","call_id":"final_wait","name":"wait","arguments":"{\"intent\":\"Wait for input\"}"}`
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"r%d","status":"completed","output":[%s]}`, n, output)
	}))
	defer s.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	sess, err := Open(ctx, Config{Provider: "responses", BaseURL: s.URL, Model: "fixture", CAFile: ca, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)
	text, err := sess.testMessage(ctx, "ws", "agent", "你好", centerpolicy.Subject{})
	if err != nil || text != "" || calls.Load() != 1 {
		t.Fatalf("wait=%q err=%v calls=%d", text, err, calls.Load())
	}
	text, err = sess.testMessage(ctx, "ws", "agent", "next-event", centerpolicy.Subject{})
	if err != nil || text != "你好" || calls.Load() != 2 {
		t.Fatalf("reply=%q err=%v calls=%d", text, err, calls.Load())
	}
}

func TestRunFailureNoticeSurvivesWorkerRestart(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()
	reports := make(chan centerprotocol.AgentRunFailure, 4)
	var requests atomic.Int32
	var available atomic.Bool
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/responses":
			requests.Add(1)
			http.Error(w, "private upstream detail", http.StatusBadGateway)
		case "/v1/agent-failure":
			if got := requests.Load(); got != 6 {
				t.Errorf("failure notice after %d attempts, want 6", got)
			}
			var report centerprotocol.AgentRunFailure
			decoder := json.NewDecoder(r.Body)
			decoder.DisallowUnknownFields()
			if err := decoder.Decode(&report); err != nil || report.NoticeID == "" {
				t.Errorf("invalid failure notice: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			if available.Load() {
				w.WriteHeader(http.StatusNoContent)
			} else {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
			reports <- report
		default:
			t.Errorf("unexpected request %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Provider: "responses", BaseURL: server.URL + "/v1", Model: "fixture", CAFile: ca,
		Timeout: time.Second, StateDir: t.TempDir(), ToolHTTP: server.Client(), ToolBaseURL: server.URL,
	}
	first, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { first.Close(t.Context()) })
	if _, err := first.testMessage(ctx, "ws", "agent", "hello", centerpolicy.Subject{}); err == nil {
		t.Fatal("expected model request to fail")
	}
	receive := func() centerprotocol.AgentRunFailure {
		t.Helper()
		select {
		case report := <-reports:
			return report
		case <-ctx.Done():
			t.Fatal("no failure notice")
			return centerprotocol.AgentRunFailure{}
		}
	}
	before := receive()
	if before.Code != "model_recovering" {
		t.Fatalf("failure code: %q", before.Code)
	}
	if err := first.Close(ctx); err != nil {
		t.Fatal(err)
	}
	available.Store(true)
	second, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close(t.Context())
	if after := receive(); after != before || after.WorkspaceID != "ws" || after.AgentID != "agent" {
		t.Fatalf("failure notice changed after restart: %+v, want %+v", after, before)
	}
	ref := engine.AgentRef{WorkspaceID: "ws", AgentID: "agent"}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		record, err := second.st.Load(ctx, ref)
		if err != nil {
			t.Fatal(err)
		}
		if record.Checkpoint.FailureNoticeID == "" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("failure notice was not acknowledged")
		case <-tick.C:
		}
	}
	if got := requests.Load(); got != 6 {
		t.Fatalf("notice delivery retried model inference: %d calls", got)
	}
}
