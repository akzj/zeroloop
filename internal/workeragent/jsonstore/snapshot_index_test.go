package jsonstore

import (
	"fmt"
	"os"
	"testing"

	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/protocol"
)

func TestSnapshotPageFork(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	keys := &testWorkspaceKeys{keys: map[string][]byte{}}
	s, err := OpenEncrypted(ctx, dir, keys, false)
	must(err)
	a := protocol.AgentRef{WorkspaceID: "w", AgentID: "a"}
	cp := checkpoint.Checkpoint{State: checkpoint.Idle}
	must(s.CreateWorkspace(ctx, "w"))
	must(s.CreateAgent(ctx, a, cp))
	rev := protocol.Revision(1)
	const count = 2*pageSize + 2
	for v := 1; v <= count; v++ {
		var messages []protocol.Message
		if v != pageSize+1 {
			cp.HistoryThrough++
			messages = []protocol.Message{{Kind: protocol.AssistantMessage, Payload: []byte(`"reply"`)}}
		}
		cp.ContextVersion++
		cp.ContextSummary = fmt.Sprint(v)
		cp.SnapshotRef = &history.Selection{Through: cp.HistoryThrough, Retained: history.Ranges{{First: cp.HistoryThrough, Last: cp.HistoryThrough}}}
		rev, err = s.Commit(ctx, a, rev, cp, messages)
		must(err)
	}
	s, err = OpenEncrypted(ctx, dir, keys, false)
	must(err)
	r, err := s.read(ctx, a)
	must(err)
	if len(r.SnapshotPages) != 2 || len(r.Snapshots) != 2 {
		t.Fatal("unbounded snapshot tail")
	}
	_, bounds, err := s.ContextInfo(ctx, a)
	must(err)
	if len(bounds) != count-1 {
		t.Fatal("repeated boundary not coalesced", len(bounds))
	}
	for i, b := range bounds {
		if b.Through != uint64(i+1) || b.Reply != replyID(a, history.Seq(i+1)) {
			t.Fatal("wrong boundary", i, b)
		}
	}
	fork := func(target history.Seq, want int) {
		t.Helper()
		b := protocol.AgentRef{WorkspaceID: "w", AgentID: protocol.AgentID(fmt.Sprintf("b%d", target))}
		must(s.Fork(ctx, b, "a", replyID(a, target)))
		child, err := s.read(ctx, b)
		must(err)
		for i, p := range child.SnapshotPages {
			if p != r.SnapshotPages[i] || p.Last.Through >= target {
				t.Fatal("wrong shared page")
			}
		}
		if len(child.SnapshotPages) != want/pageSize || len(child.Snapshots) != want%pageSize {
			t.Fatal("wrong cut", target)
		}
		c, err := s.Load(ctx, b)
		must(err)
		if c.Checkpoint.ContextSummary != fmt.Sprint(want) || c.Checkpoint.ContextVersion != uint64(want) {
			t.Fatal("wrong snapshot", target, c.Checkpoint.ContextSummary)
		}
	}
	fork(pageSize, pageSize-1)
	fork(pageSize+1, pageSize+1)
	fork(2*pageSize-1, 2*pageSize-1)
	// Complete pages can be referenced without reading their contents.
	must(os.Remove(s.objectPath("w", r.SnapshotPages[0].Key)))
	fork(2*pageSize, 2*pageSize)
	fork(2*pageSize+1, 2*pageSize+1)
	_, err = s.Load(ctx, a)
	must(err)
	_, err = s.ContextUsage(ctx, a)
	must(err)
	if _, _, err = s.ContextInfo(ctx, a); err == nil {
		t.Fatal("incomplete timeline silently returned")
	}
}
