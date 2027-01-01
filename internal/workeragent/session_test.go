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
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/pkg/engine"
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
		case 4:
			var items []struct{ Role, Content string }
			if json.Unmarshal(body.Messages, &items) != nil || len(items) != 4 || items[0].Role != "system" || items[1].Content != "first" || items[2].Role != "assistant" || items[2].Content != "one" || items[3].Content != "fork-input" {
				t.Error("unexpected branch history")
			}
			text = "fork-output"
		}

		w.Header().Set("Content-Type", "application/json")

		fmt.Fprintf(w, `{"id":"c","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":%q}}]}`, text)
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

	got, err := sess.testMessage(ctx, "ws", "a", "first", centerpolicy.Subject{})
	if err != nil || got != "one" {
		t.Fatalf("turn1: %q %v", got, err)
	}
	got, err = sess.testMessage(ctx, "ws", "b", "other", centerpolicy.Subject{})
	if err != nil || got != "two" {
		t.Fatalf("turn2: %q %v", got, err)
	}
	got, err = sess.testMessage(ctx, "ws", "a", "again", centerpolicy.Subject{})
	if err != nil || got != "three" {
		t.Fatalf("turn3: %q %v", got, err)
	}

	point := storeprotocol.BranchPoint{AgentID: "a", MessageID: centerprotocol.ReplyID("ws", "a", "user", "2")}
	got, err = sess.testMessage(ctx, "ws", "fork", "fork-input", centerpolicy.Subject{}, point)
	if err != nil || !strings.Contains(got, "fork-output") {
		t.Fatal(err, got)
	}
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := sess.testMessage(cancelCtx, "ws", "a", "nope", centerpolicy.Subject{}); err == nil {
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

		w.Header().Set("Content-Type", "application/json")

		fmt.Fprintf(w, `{"id":"c","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":%q}}]}`, text)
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
	got, err := sess.testMessage(ctx, "ws", "a", "first", centerpolicy.Subject{})
	if err != nil || got != "one" {
		t.Fatalf("turn1: %q %v", got, err)
	}
	ref := engine.AgentRef{WorkspaceID: "ws", AgentID: "a"}
	record, err := sess.st.Load(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	history, err := sess.st.ReadHistory(ctx, ref, 0, record.Checkpoint.HistoryThrough)
	if err != nil || len(history) == 0 || history[0].EventID == "" || history[0].WorkspaceSeq != 1 || history[0].AgentSeq != 1 {
		t.Fatalf("recorded input: %+v %v", history, err)
	}
	first := storeprotocol.ChatDelivery(storeprotocol.ChatMessage{
		ID: strings.TrimPrefix(history[0].EventID, "chat:"), WorkspaceID: "ws", AgentID: "a",
		Kind: storeprotocol.ChatUser, Text: "first",
	})
	first.WorkspaceSeq, first.AgentSeq = 1, 1
	// Reproduce a restart after the mailbox write, before publishing its cursor.
	if err := os.Remove(filepath.Join(dir, "runtime", "inbox", "ws.json")); err != nil {
		t.Fatal(err)
	}
	if err := sess.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "runtime")); err != nil {
		t.Fatalf("session file: %v", err)
	}
	sess, err = Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)
	for range 2 {
		if err := sess.Post(ctx, first); err != nil {
			t.Fatal("replay first delivery:", err)
		}
	}
	gap := storeprotocol.ChatDelivery(storeprotocol.ChatMessage{
		ID: "gap", WorkspaceID: "ws", AgentID: "a", Kind: storeprotocol.ChatUser, Text: "must not arrive",
	})
	gap.WorkspaceSeq, gap.AgentSeq = 3, 2
	if err := sess.Post(ctx, gap); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("accepted a workspace sequence gap: %v", err)
	}
	gap.WorkspaceSeq, gap.AgentSeq = 2, 3
	if err := sess.Post(ctx, gap); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("accepted an Agent sequence gap: %v", err)
	}
	tampered := first
	tampered.Event.Payload = json.RawMessage(`"changed"`)
	if err := sess.Post(ctx, tampered); !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("accepted a changed replay: %v", err)
	}
	got, err = sess.testMessage(ctx, "ws", "a", "again", centerpolicy.Subject{})
	if err != nil || got != "two" {
		t.Fatalf("turn2: %q %v", got, err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("replayed input reached model: %d calls", got)
	}

}

func bytesContains(raw json.RawMessage, mark string) bool {
	return strings.Contains(string(raw), mark)
}

var testMessageID atomic.Uint64

// The fixture observes committed history after enqueueing, just as a separate
// client would observe a conversation. The Worker intake never waits here.
func (s *Session) testMessage(ctx context.Context, workspace, agent, text string, _ centerpolicy.Subject, branch ...storeprotocol.BranchPoint) (string, error) {
	ref := engine.AgentRef{WorkspaceID: engine.WorkspaceID(workspace), AgentID: engine.AgentID(agent)}
	before, err := s.st.Load(ctx, ref)
	if err != nil && !errors.Is(err, engine.ErrNotFound) {
		return "", err
	}
	msg := storeprotocol.ChatMessage{
		ID: fmt.Sprintf("event-%d", testMessageID.Add(1)), WorkspaceID: workspace, AgentID: agent, Kind: storeprotocol.ChatUser, Text: text,
	}
	cursor, err := s.readInboxCursor(ctx, workspace)
	if err != nil {
		return "", err
	}
	delivery := storeprotocol.ChatDelivery(msg)
	if len(branch) > 0 {
		delivery.Branch = &branch[0]
	}
	delivery.WorkspaceSeq, delivery.AgentSeq = cursor.Through+1, cursor.Agents[agent]+1
	if err := s.Post(ctx, delivery); err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		status, err := s.eng.Status(ctx, ref)
		if err != nil {
			return "", err
		}
		if status.Recovery != nil {
			return "", errors.New(status.Recovery.Code)
		}
		if status.Failure != "" {
			return "", errors.New(status.Failure)
		}
		if status.State == engine.Idle && status.Pending == 0 {
			record, err := s.st.Load(ctx, ref)
			if err != nil {
				return "", err
			}
			entries, err := s.st.ReadHistory(ctx, ref, before.Checkpoint.HistoryThrough, record.Checkpoint.HistoryThrough)
			if err != nil {
				return "", err
			}
			var texts []string
			for _, entry := range entries {
				if entry.Kind != engine.AssistantMessage {
					continue
				}
				var text string
				if err := json.Unmarshal(entry.Payload, &text); err != nil {
					return "", err
				}
				texts = append(texts, text)
			}
			return strings.Join(texts, "\n"), nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}

func TestArchivedInboxAndRestart(t *testing.T) {
	ctx := t.Context()
	cfg := Config{Provider: "chat", BaseURL: "https://fixture.invalid/v1", Model: "fixture", Timeout: 5 * time.Second, StateDir: t.TempDir()}
	sess, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if sess != nil {
			sess.Close(ctx)
		}
	}()
	ref := engine.AgentRef{WorkspaceID: "ws", AgentID: "a"}
	msg := storeprotocol.ChatDelivery(storeprotocol.ChatMessage{WorkspaceID: "ws", AgentID: "a", ID: "first", Kind: storeprotocol.ChatUser, Text: "queued"})
	msg.WorkspaceSeq, msg.AgentSeq = 1, 1
	cmd := centerprotocol.InboxDelivery{ChatRef: msg.ChatRef, Lifecycle: "archive"}
	cmd.WorkspaceSeq = 3
	for _, m := range []centerprotocol.InboxDelivery{cmd, msg, cmd} {
		if err = sess.Post(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if err = sess.Close(ctx); err != nil {
		t.Fatal(err)
	}
	sess, err = Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = sess.eng.Resume(ctx, ref); !errors.Is(err, engine.ErrInvalidState) {
		t.Fatal(err)
	}
	if err = sess.eng.RequestCompact(ctx, ref); !errors.Is(err, engine.ErrInvalidState) {
		t.Fatal(err)
	}
	cmd.Lifecycle = "unarchive"
	cmd.WorkspaceSeq = 4
	for range 2 {
		if err = sess.Post(ctx, cmd); err != nil {
			t.Fatal(err)
		}
	}
	if got := sess.Control(ctx, ref, "resume"); got.State != "unknown" {
		t.Fatal("stale resume", got)
	}
	st, err := sess.eng.Status(ctx, ref)
	if err != nil || st.State != engine.Stopped || st.Pending != 1 || st.HistoryThrough != 0 {
		t.Fatal(st, err)
	}
	cursor, err := sess.readInboxCursor(ctx, "ws")
	if err != nil || cursor.Through != 1 || cursor.Agents["a"] != 1 {
		t.Fatal(cursor, err)
	}
	cmd.Lifecycle = "archive"
	cmd.WorkspaceSeq = 3
	if err = sess.Post(ctx, cmd); !errors.Is(err, engine.ErrConflict) {
		t.Fatal(err)
	}
}
