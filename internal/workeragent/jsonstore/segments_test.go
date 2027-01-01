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
		cp.ContextUsage = &modelcontext.Usage{TotalTokens: int64(through)}
		_, e = s.Commit(ctx, ref, r.Revision, cp, list)
		must(e)
	}
	for _, through := range []history.Seq{300, 700, 2000} {
		if through == 700 {
			appendThrough(a, 340)
			appendThrough(a, 342)
		}
		appendThrough(a, through)
		r, e := s.Load(ctx, a)
		must(e)
		cp := r.Checkpoint
		cp.ContextSummary = fmt.Sprintf("private-summary-%d", through)
		cp.ContextVersion++
		cp.ContextNotes = cp.ContextSummary + "-notes"
		cp.ContextUsage = nil
		cp.SnapshotRef = &history.Selection{Through: through, Retained: history.Ranges{{First: through - 19, Last: through}}}
		_, e = s.Commit(ctx, a, r.Revision, cp, nil)
		must(e)
		if _, e = s.Commit(ctx, a, r.Revision, cp, nil); !errors.Is(e, protocol.ErrConflict) {
			t.Fatal(e)
		}
	}
	appendThrough(a, 2200)
	s, err = OpenEncrypted(ctx, dir, keys, false)
	must(err)
	src, err := s.read(ctx, a)
	must(err)
	if len(src.Snapshots) != 3 {
		t.Fatal(src.Snapshots)
	}
	for _, tc := range []struct{ target, base history.Seq }{{50, 0}, {300, 0}, {330, 300}, {340, 300}, {700, 300}, {850, 700}, {2000, 700}, {2100, 2000}} {
		b := protocol.AgentRef{WorkspaceID: "ws", AgentID: protocol.AgentID(fmt.Sprintf("b%d", tc.target))}
		must(s.Fork(ctx, b, "a", replyID(a, tc.target)))
		child, e := s.read(ctx, b)
		must(e)
		must(s.resolveSnapshot(ctx, child))
		cp := child.Checkpoint
		want := ""
		if tc.base > 0 {
			want = fmt.Sprintf("private-summary-%d", tc.base)
			if child.Segments[0].Key != src.Segments[0].Key || child.Snapshots[0].Key != src.Snapshots[0].Key {
				t.Fatal("prefix duplicated")
			}
		}
		if cp.ContextSummary != want || cp.HistoryThrough != tc.target || len(cp.Deliveries) > 0 {
			t.Fatal(tc, cp.ContextSummary)
		}
		entries, e := modelcontext.Snapshot(s, b, tc.target, cp.SnapshotRef).ReadAfter(ctx, 0)
		must(e)
		if entries[len(entries)-1].Seq != tc.target {
			t.Fatal("cut", tc)
		}
		if tc.base > 0 && (cp.ContextNotes != want+"-notes" || cp.ContextVersion != child.Snapshots[len(child.Snapshots)-1].Version) {
			t.Fatal("snapshot mismatch", tc)
		}
		if tc.target == 340 {
			if cp.SnapshotRef.Key != src.Snapshots[0].Key || len(entries) != 60 || entries[0].Seq != 281 || cp.ContextUsage == nil || cp.ContextUsage.TotalTokens != 340 {
				t.Fatal("incorrect interval", len(entries), cp.ContextUsage)
			}
			obj, e := s.object(ctx, "ws", child.Segments[len(child.Segments)-1].Key)
			must(e)
			if len(obj.Usage) != 1 || obj.Usage[0].Through != 340 {
				t.Fatal("future usage", obj.Usage)
			}
		}
		if tc.target == 330 {
			if cp.ContextUsage != nil {
				t.Fatal("future tokens")
			}
			if len(entries) != 49 || entries[0].Seq != 281 || entries[0].SourceAgent != "a" || entries[30].CallID != "complete" || entries[31].CallID != "complete" || entries[len(entries)-2].Seq != 328 {
				t.Fatal("tool pairing", len(entries))
			}
			appendThrough(b, 334)
			c := protocol.AgentRef{WorkspaceID: "ws", AgentID: "c"}
			must(s.Fork(ctx, c, b.AgentID, replyID(b, 334)))
			nested, e := s.Load(ctx, c)
			must(e)
			_, boundaries, e := s.ContextInfo(ctx, c)
			must(e)
			if len(boundaries) != 1 || boundaries[0].Through != 300 || nested.Checkpoint.SnapshotRef.Active(334).Contains(329) {
				t.Fatal("invalid derived context", boundaries)
			}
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
	must(s.resolveSnapshot(ctx, src))
	cp := src.Checkpoint
	active, e := modelcontext.Snapshot(s, a, 2200, cp.SnapshotRef).ReadAfter(ctx, 0)
	must(e)
	if len(active) != 220 {
		t.Fatal(len(active))
	}
	if _, e = s.ReadHistory(ctx, a, 0, 1); e == nil {
		t.Fatal("missing raw segment ignored")
	}
}

func TestLegacySnapshotRejected(t *testing.T) {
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
	old := record{Ref: a, AgentRecord: checkpoint.AgentRecord{Revision: 7, Checkpoint: checkpoint.Checkpoint{State: checkpoint.Idle, ContextSummary: "legacy-memory", HistoryThrough: 4}}}
	for n := 1; n <= 4; n++ {
		old.History = append(old.History, history.Entry{Seq: history.Seq(n), Message: protocol.Message{Kind: protocol.AssistantMessage, Payload: []byte(`"reply"`)}})
	}
	if err = s.write(ctx, "ws", s.agentPath(a), &old); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Load(ctx, a); err == nil {
		t.Fatal("legacy load")
	}
	if err = s.Fork(ctx, protocol.AgentRef{WorkspaceID: "ws", AgentID: "child"}, a.AgentID, replyID(a, 2)); err == nil {
		t.Fatal("legacy fork")
	}
}
