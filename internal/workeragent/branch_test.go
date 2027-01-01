package workeragent

import (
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

func TestBranchRestoresSnapshotWithoutExtraInference(t *testing.T) {
	var normal atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages json.RawMessage `json:"messages"`
		}
		if json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("payload")
		}
		raw := string(body.Messages)
		normal.Add(1)
		for _, want := range []string{"branch-memory", "retained", "文文", "cut-reply", "new-question"} {
			if !strings.Contains(raw, want) {
				t.Errorf("missing %s", want)
			}
		}
		if strings.Contains(raw, "old-content") || strings.Contains(raw, "future-secret") {
			t.Error("excluded text in request")
		}
		reply := "done"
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
	entries := []protocol.Message{{Kind: protocol.UserMessage, Payload: data}, {Kind: protocol.AssistantMessage, Payload: []byte(`"retained"`)}}
	cp := engine.Checkpoint{HistoryThrough: 2, State: engine.Idle}
	rev, err := sess.st.Commit(ctx, a, 1, cp, entries)
	if err != nil {
		t.Fatal(err)
	}
	cp.LastModelInputThrough = 2
	cp.ContextSummary = "branch-memory"
	cp.SnapshotRef = &history.Selection{Through: 2, Retained: history.Ranges{{First: 2, Last: 2}}}
	cp.ContextVersion = 1
	rev, err = sess.st.Commit(ctx, a, rev, cp, nil)
	if err != nil {
		t.Fatal(err)
	}
	delta, _ := json.Marshal(strings.Repeat("文", 25000))
	cp.HistoryThrough = 5
	entries = []protocol.Message{{Kind: protocol.UserMessage, Payload: delta}, {Kind: protocol.AssistantMessage, Payload: []byte(`"cut-reply"`)}, {Kind: protocol.UserMessage, Payload: []byte(`"future-secret"`)}}
	if _, err = sess.st.Commit(ctx, a, rev, cp, entries); err != nil {
		t.Fatal(err)
	}
	if err := sess.eng.SetArchived(ctx, a, true, 1); err != nil {
		t.Fatal(err)
	}
	point := centerprotocol.BranchPoint{AgentID: "original", MessageID: centerprotocol.ReplyID("ws", "original", "user", "4")}
	got, err := sess.testMessage(ctx, "ws", "child", "new-question", centerpolicy.Subject{}, point)
	if err != nil || !strings.Contains(got, "done") || normal.Load() != 1 {
		t.Fatal(got, err, normal.Load())
	}
	record, err := sess.st.Load(ctx, protocol.AgentRef{WorkspaceID: "ws", AgentID: "child"})
	if err != nil || record.Checkpoint.ArchiveFence || record.Checkpoint.LifecycleVersion != 0 || record.Checkpoint.ContextSummary != "branch-memory" {
		t.Fatal("branch checkpoint", err)
	}
}
