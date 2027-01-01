package jsonstore

import (
	"bytes"
	"os"
	"testing"

	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
)

func TestSelfContainedSelection(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	s, err := Open(dir)
	must(err)
	a := protocol.AgentRef{WorkspaceID: "ws", AgentID: "a"}
	must(s.CreateWorkspace(ctx, "ws"))
	cp := checkpoint.Checkpoint{State: checkpoint.Idle}
	must(s.CreateAgent(ctx, a, cp))
	message := protocol.Message{Kind: protocol.AssistantMessage, Payload: []byte(`"reply"`)}
	cp.HistoryThrough = 2
	rev, err := s.Commit(ctx, a, 1, cp, []protocol.Message{message, message})
	must(err)
	cp.ContextVersion = 1
	cp.ContextSummary = "first-summary"
	cp.SnapshotRef = &history.Selection{Through: 2, Retained: history.Ranges{{First: 2, Last: 2}}}
	rev, err = s.Commit(ctx, a, rev, cp, nil)
	must(err)
	old, err := s.Load(ctx, a)
	must(err)
	cp.ContextVersion++
	cp.ContextSummary = "second-summary"
	cp.ContextNotes = "frozen-notes"
	cp.SnapshotRef = &history.Selection{Through: 2}
	rev, err = s.Commit(ctx, a, rev, cp, nil)
	must(err)
	cp.HistoryThrough = 3
	_, err = s.Commit(ctx, a, rev, cp, []protocol.Message{message})
	must(err)
	raw, err := os.ReadFile(s.agentPath(a))
	must(err)
	for _, v := range []string{"second-summary", "frozen-notes", "retained_message_ids", "context_removed"} {
		if bytes.Contains(raw, []byte(v)) {
			t.Fatal("duplicated snapshot content", v)
		}
	}
	must(os.Remove(s.objectPath("ws", old.Checkpoint.SnapshotRef.Key)))
	s, err = Open(dir)
	must(err)
	b := protocol.AgentRef{WorkspaceID: "ws", AgentID: "child"}
	must(s.Fork(ctx, b, "a", replyID(a, 3)))
	for _, ref := range []protocol.AgentRef{a, b} {
		record, err := s.Load(ctx, ref)
		must(err)
		view := record.Checkpoint.SnapshotRef
		if view == nil || view.Through != 2 || len(view.Retained) != 0 || record.Checkpoint.ContextSummary != "second-summary" || record.Checkpoint.ContextNotes != "frozen-notes" {
			t.Fatal("wrong snapshot", view)
		}
		active, err := modelcontext.Snapshot(s, ref, 3, view).ReadAfter(ctx, 0)
		must(err)
		if len(active) != 1 || active[0].Seq != 3 {
			t.Fatal("empty selection replayed old records", active)
		}
	}
	record, err := s.Load(ctx, a)
	must(err)
	must(os.Remove(s.objectPath("ws", record.Checkpoint.SnapshotRef.Key)))
	if _, err := s.Load(ctx, b); err == nil {
		t.Fatal("lost snapshot silently ignored")
	}
}
