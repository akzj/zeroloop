package jsonstore

import (
	"bytes"
	"errors"
	"fmt"
	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
	"os"
	"path/filepath"
	"testing"
)

func TestHistoryIntervals(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	keys := &testWorkspaceKeys{keys: map[string][]byte{}}
	s, err := OpenEncrypted(ctx, dir, keys, false)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(err)
	a := protocol.AgentRef{WorkspaceID: "ws", AgentID: "a"}
	must(s.CreateWorkspace(ctx, a.WorkspaceID))
	must(s.CreateAgent(ctx, a, checkpoint.Checkpoint{State: checkpoint.Idle}))
	appendThrough := func(ref protocol.AgentRef, through history.Seq) {
		t.Helper()
		r, e := s.Load(ctx, ref)
		must(e)
		cp := r.Checkpoint
		var list []protocol.Message
		for seq := cp.HistoryThrough + 1; seq <= through; seq++ {
			m := protocol.Message{Kind: protocol.AssistantMessage, Payload: []byte(fmt.Sprintf(`"private-%d"`, seq))}
			if seq%2 == 1 {
				m.Kind = protocol.UserMessage
			}
			switch seq {
			case 311:
				m.Kind = protocol.ToolCall
				m.CallID = "complete"
			case 312:
				m.Kind = protocol.ToolResult
				m.CallID = "complete"
			case 329:
				m.Kind = protocol.ToolCall
				m.CallID = "unfinished"
			case 331:
				m.Kind = protocol.ToolResult
				m.CallID = "unfinished"
			}
			list = append(list, m)
		}
		cp.HistoryThrough = through
		_, e = s.Commit(ctx, ref, r.Revision, cp, list)
		must(e)
	}
	for _, through := range []history.Seq{300, 500, 800} {
		appendThrough(a, through)
		r, e := s.Load(ctx, a)
		must(e)
		cp := r.Checkpoint
		cp.ContextSummary = fmt.Sprintf("private-summary-%d", through)
		cp.ContextRemoved = nil
		for seq := history.Seq(1); seq <= through-20; seq++ {
			cp.ContextRemoved = append(cp.ContextRemoved, seq)
		}
		_, e = s.Commit(ctx, a, r.Revision, cp, nil)
		must(e)
		if _, e = s.Commit(ctx, a, r.Revision, cp, nil); !errors.Is(e, protocol.ErrConflict) {
			t.Fatal(e)
		}
	}
	appendThrough(a, 1000)
	s, err = OpenEncrypted(ctx, dir, keys, false)
	must(err)
	src, err := s.read(ctx, a)
	must(err)
	if len(src.Snapshots) != 3 {
		t.Fatal(src.Snapshots)
	}
	for _, tc := range []struct{ target, base history.Seq }{{50, 0}, {300, 0}, {330, 300}, {500, 300}, {620, 500}, {850, 800}} {
		b := protocol.AgentRef{WorkspaceID: "ws", AgentID: protocol.AgentID(fmt.Sprintf("b%d", tc.target))}
		must(s.Fork(ctx, b, "a", replyID(a, tc.target)))
		child, e := s.read(ctx, b)
		must(e)
		cp := child.Checkpoint
		want := ""
		if tc.base > 0 {
			want = fmt.Sprintf("private-summary-%d", tc.base)
			if child.Segments[0].Key != src.Segments[0].Key || child.Snapshots[0].Key != src.Snapshots[0].Key {
				t.Fatal("prefix duplicated")
			}
		}
		if cp.ContextSummary != want || cp.HistoryThrough != tc.target || cp.BranchThrough != tc.target || len(cp.Deliveries) > 0 || cp.ContextUsage != nil {
			t.Fatal(tc, cp.ContextSummary)
		}
		entries, e := modelcontext.Snapshot(s, b, tc.target, cp.ContextRemoved).ReadAfter(ctx, 0)
		must(e)
		if entries[len(entries)-1].Seq != tc.target {
			t.Fatal("cut", tc)
		}
		if tc.target == 330 {
			if len(entries) != 49 || entries[0].Seq != 281 || entries[0].SourceAgent != "a" || entries[30].CallID != "complete" || entries[31].CallID != "complete" || entries[len(entries)-2].Seq != 328 {
				t.Fatal("tool pairing", len(entries))
			}
			appendThrough(b, 334)
			c := protocol.AgentRef{WorkspaceID: "ws", AgentID: "c"}
			must(s.Fork(ctx, c, b.AgentID, replyID(b, 334)))
			nested, e := s.Load(ctx, c)
			must(e)
			if nested.Checkpoint.ContextSummary != want {
				t.Fatal("nested snapshot")
			}
		}
	}
	paths, err := filepath.Glob(filepath.Join(s.workspace("ws"), "*.json"))
	must(err)
	for _, path := range paths {
		raw, e := os.ReadFile(path)
		must(e)
		if bytes.Contains(raw, []byte("private-")) {
			t.Fatal("unsealed data")
		}
	}
	// An omitted segment is never opened, even after a restart.
	must(os.Remove(s.objectPath("ws", src.Segments[0].Key)))
	cp := src.Checkpoint
	active, e := modelcontext.Snapshot(s, a, 1000, cp.ContextRemoved).ReadAfter(ctx, 0)
	must(e)
	if len(active) != 220 {
		t.Fatal(len(active))
	}
	if _, e = s.ReadHistory(ctx, a, 0, 1); e == nil {
		t.Fatal("missing raw segment ignored")
	}
}

func TestLegacySnapshotMigration(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := protocol.AgentRef{WorkspaceID: "ws", AgentID: "parent"}
	if err = s.CreateWorkspace(ctx, "ws"); err != nil {
		t.Fatal(err)
	}
	// A pre-upgrade record has one working summary and no snapshot index.
	old := record{Ref: a, AgentRecord: checkpoint.AgentRecord{Revision: 7, Checkpoint: checkpoint.Checkpoint{State: checkpoint.Idle, ContextSummary: "legacy-memory", HistoryThrough: 4, ContextRemoved: []history.Seq{1, 2}}}}
	for n := 1; n <= 4; n++ {
		old.History = append(old.History, history.Entry{Seq: history.Seq(n), Message: protocol.Message{Kind: protocol.AssistantMessage, Payload: []byte(`"reply"`)}})
	}
	if err = s.write(ctx, "ws", s.agentPath(a), &old); err != nil {
		t.Fatal(err)
	}
	cp := old.Checkpoint
	cp.HistoryThrough = 5
	if _, err = s.Commit(ctx, a, 7, cp, []protocol.Message{{Kind: protocol.AssistantMessage, Payload: []byte(`"new"`)}}); err != nil {
		t.Fatal(err)
	}
	keys := &testWorkspaceKeys{keys: map[string][]byte{}}
	s, err = OpenEncrypted(ctx, dir, keys, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		agent protocol.AgentID
		n     history.Seq
		want  string
	}{{"early", 2, ""}, {"current", 5, "legacy-memory"}} {
		child := protocol.AgentRef{WorkspaceID: "ws", AgentID: test.agent}
		if err = s.Fork(ctx, child, a.AgentID, replyID(a, test.n)); err != nil {
			t.Fatal(err)
		}
		record, err := s.Load(ctx, child)
		if err != nil || record.Checkpoint.ContextSummary != test.want {
			t.Fatalf("%s: summary %q, err %v", test.agent, record.Checkpoint.ContextSummary, err)
		}
	}
}
