package workeragent

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
)

func TestSessionTurnReusesAndIsolatesAgents(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "https://ambient.invalid/v1")
	t.Setenv("OPENAI_API_KEY", "ambient")
	var calls atomic.Int32
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "path", 404)
			return
		}
		var body struct {
			Messages json.RawMessage `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		n := calls.Add(1)
		text := "reply"
		switch n {
		case 1:
			if !bytesContains(body.Messages, "first") {
				t.Error("missing first")
			}
			text = "one"
		case 2:
			if !bytesContains(body.Messages, "other") || bytesContains(body.Messages, "first") {
				t.Error("agent isolation failed")
			}
			text = "two"
		case 3:
			if !bytesContains(body.Messages, "first") || !bytesContains(body.Messages, "one") || !bytesContains(body.Messages, "again") {
				t.Error("history not reused")
			}
			text = "three"
		}
		id := fmt.Sprintf("call_%d", n)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"c","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":%q,"tool_calls":[{"type":"function","id":%q,"function":{"name":"wait","arguments":"{}"}}]}}]}`, text, id)
	}))
	defer s.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Provider: "chat", BaseURL: s.URL + "/v1", Model: "fixture", CAFile: ca, Timeout: 5 * time.Second}
	ctx := t.Context()
	sess, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	got, err := sess.Turn(ctx, "ws", "a", "first", centerpolicy.Subject{})
	if err != nil || got != "one" {
		t.Fatalf("turn1: %q %v", got, err)
	}
	got, err = sess.Turn(ctx, "ws", "b", "other", centerpolicy.Subject{})
	if err != nil || got != "two" {
		t.Fatalf("turn2: %q %v", got, err)
	}
	got, err = sess.Turn(ctx, "ws", "a", "again", centerpolicy.Subject{})
	if err != nil || got != "three" {
		t.Fatalf("turn3: %q %v", got, err)
	}

	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := sess.Turn(cancelCtx, "ws", "a", "nope", centerpolicy.Subject{}); err == nil {
		t.Fatal("canceled turn succeeded")
	}
}

func TestSessionPersistsAcrossOpen(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "https://ambient.invalid/v1")
	t.Setenv("OPENAI_API_KEY", "ambient")
	var calls atomic.Int32
	s := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "path", 404)
			return
		}
		var body struct {
			Messages json.RawMessage `json:"messages"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		n := calls.Add(1)
		text := "reply"
		switch n {
		case 1:
			if !bytesContains(body.Messages, "first") {
				t.Error("missing first")
			}
			text = "one"
		case 2:
			if !bytesContains(body.Messages, "first") || !bytesContains(body.Messages, "one") || !bytesContains(body.Messages, "again") {
				t.Error("history not persisted")
			}
			text = "two"
		}
		id := fmt.Sprintf("call_%d", n)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"c","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":%q,"tool_calls":[{"type":"function","id":%q,"function":{"name":"wait","arguments":"{}"}}]}}]}`, text, id)
	}))
	defer s.Close()
	dir := t.TempDir()
	ca := filepath.Join(dir, "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: s.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Provider: "chat", BaseURL: s.URL + "/v1", Model: "fixture", CAFile: ca, Timeout: 5 * time.Second, StateDir: dir}
	ctx := t.Context()
	sess, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	got, err := sess.Turn(ctx, "ws", "a", "first", centerpolicy.Subject{})
	if err != nil || got != "one" {
		t.Fatalf("turn1: %q %v", got, err)
	}
	if err := sess.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "session.json")); err != nil {
		t.Fatalf("session file: %v", err)
	}
	sess, err = Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)
	got, err = sess.Turn(ctx, "ws", "a", "again", centerpolicy.Subject{})
	if err != nil || got != "two" {
		t.Fatalf("turn2: %q %v", got, err)
	}
}

func bytesContains(raw json.RawMessage, mark string) bool {
	return strings.Contains(string(raw), mark)
}
