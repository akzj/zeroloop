package workeragent

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/workeragent/jsonstore"
	"github.com/akzj/zeroloop/pkg/engine"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/protocol"
)

func TestBranchUnavailable(t *testing.T) {
	source := protocol.AgentRef{WorkspaceID: "w", AgentID: "a"}
	st, err := jsonstore.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if err = st.CreateWorkspace(ctx, "w"); err != nil {
		t.Fatal(err)
	}
	if err = st.CreateUnavailableBranch(ctx, source); err != nil {
		t.Fatal(err)
	}
	if _, err = st.ReadHistory(ctx, source, 0, 0); !errors.Is(err, protocol.ErrNotFound) {
		t.Fatal(err)
	}
}

type branchEntries []history.Entry

func (b branchEntries) Through() history.Seq { return history.Seq(len(b)) }

func (b branchEntries) ReadAfter(_ context.Context, after history.Seq) ([]history.Entry, error) {
	return b[after:], nil
}

func TestBranchBudget(t *testing.T) {
	entries := branchEntries{{Seq: 1, Message: protocol.Message{Kind: protocol.ToolCall, CallID: "x"}}, {Seq: 2, Message: protocol.Message{Kind: protocol.ToolResult, CallID: "x", Payload: []byte(strings.Repeat("历史", 5000))}}, {Seq: 3, Message: protocol.Message{Kind: protocol.AssistantMessage, Payload: []byte(`"cut"`)}}, {Seq: 4, Message: protocol.Message{Kind: protocol.UserMessage, Payload: []byte(`"new-question"`)}}}
	in := engine.ModelInput{History: entries, LastModelInputThrough: 3, ContextSummary: "previous"}
	count := 0
	applied := 0
	summarize := func(ctx context.Context, text string, n int) (string, error) {
		count++
		if !utf8.ValidString(text) || strings.Contains(text, "new-question") || len(text)+n > 8192 {
			t.Fatal("budget or cutoff")
		}
		return "handoff", nil
	}
	apply := func(text string, remove []history.Seq) error {
		applied++
		if text != "handoff" || !slices.Equal(remove, []history.Seq{1, 2}) {
			t.Fatal(text, remove)
		}
		return nil
	}
	if err := prepareBranch(t.Context(), Config{ContextWindow: 8192}, in, apply, summarize); err != nil || count < 2 || applied != 1 {
		t.Fatal(err, count, applied)
	}
	count = 0
	applied = 0
	if err := prepareBranch(t.Context(), Config{ContextWindow: 100000}, in, apply, summarize); err != nil || count != 0 || applied != 0 {
		t.Fatal(err)
	}
	entries[3].Payload = []byte(strings.Repeat("a", 9000))
	if err := prepareBranch(t.Context(), Config{ContextWindow: 8192}, in, apply, summarize); !errors.Is(err, errBranchBudget) || count != 0 {
		t.Fatal(err)
	}
}

func TestBranchPreflightBeforeInference(t *testing.T) {
	var parts, normal atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages json.RawMessage `json:"messages"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("payload")
		}
		raw := string(body.Messages)
		if len(raw) > 64000 || strings.Contains(raw, "future-secret") {
			t.Error("oversized or future request")
		}
		reply := "done"
		if strings.Contains(raw, "Summarize this earlier chat") {
			parts.Add(1)
			if strings.Contains(raw, "new-question") {
				t.Error("new input compacted")
			}
			reply = "branch-memory"
		} else {
			normal.Add(1)
			if parts.Load() < 2 || !strings.Contains(raw, "branch-memory") || !strings.Contains(raw, "new-question") || !strings.Contains(raw, "cut-reply") {
				t.Error("incorrect first input")
			}
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":"c","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":%q}}]}`, reply)
	}))
	defer server.Close()
	ctx := t.Context()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	sess, err := Open(ctx, Config{Provider: "chat", BaseURL: server.URL + "/v1", Model: "fixture", ContextWindow: 64000, CAFile: ca, Timeout: 6 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)
	a := protocol.AgentRef{WorkspaceID: "ws", AgentID: "original"}
	if err = sess.eng.CreateWorkspace(ctx, a.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	if err = sess.eng.CreateAgent(ctx, a); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(strings.Repeat("old-content ", 9000))
	entries := []protocol.Message{{Kind: protocol.UserMessage, Payload: data}, {Kind: protocol.AssistantMessage, Payload: []byte(`"cut-reply"`)}, {Kind: protocol.UserMessage, Payload: []byte(`"future-secret"`)}}
	if _, err = sess.st.Commit(ctx, a, 1, engine.Checkpoint{HistoryThrough: 3, State: engine.Idle}, entries); err != nil {
		t.Fatal(err)
	}
	point := centerprotocol.BranchPoint{AgentID: "original", MessageID: centerprotocol.ReplyID("ws", "original", "user", "2")}
	got, err := sess.testMessage(ctx, "ws", "child", "new-question", centerpolicy.Subject{}, point)
	if err != nil || !strings.Contains(got, "done") || normal.Load() != 1 {
		t.Fatal(got, err, parts.Load(), normal.Load())
	}
	record, err := sess.st.Load(ctx, protocol.AgentRef{WorkspaceID: "ws", AgentID: "child"})
	if err != nil || record.Checkpoint.ContextSummary != "branch-memory" || record.Checkpoint.BranchThrough != 0 {
		t.Fatal("branch checkpoint", err)
	}
}
