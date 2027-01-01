package jsonstore

import (
	"fmt"
	"os"
	"testing"

	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/protocol"
)

func TestPagedBranchAndSparseRead(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	keys := &testWorkspaceKeys{keys: map[string][]byte{}}
	s, err := OpenEncrypted(ctx, dir, keys, false)
	must(err)
	a := protocol.AgentRef{WorkspaceID: "ws", AgentID: "a"}
	must(s.CreateWorkspace(ctx, "ws"))
	cp := checkpoint.Checkpoint{State: checkpoint.Idle}
	must(s.CreateAgent(ctx, a, cp))
	const end = pageSize * 64
	appendMessages := func(count int, rev protocol.Revision) protocol.Revision {
		msgs := make([]protocol.Message, count)
		for i := range msgs {
			msgs[i] = protocol.Message{Kind: protocol.AssistantMessage, Payload: []byte(`"reply"`)}
		}
		cp.HistoryThrough += history.Seq(count)
		rev, err = s.Commit(ctx, a, rev, cp, msgs)
		must(err)
		return rev
	}
	rev := appendMessages(end, 1)
	cp.SnapshotRef = &history.Selection{Through: end}
	cp.ContextVersion = 1
	cp.ContextSummary = "page one"
	rev, err = s.Commit(ctx, a, rev, cp, nil)
	must(err)
	appendMessages(end+7, rev)
	s, err = OpenEncrypted(ctx, dir, keys, false)
	must(err)
	r, err := s.read(ctx, a)
	must(err)
	if len(r.Pages) != 2 || len(r.Segments) != 0 || len(r.History) != 7 || r.Snapshots[0].Anchor != replyID(a, end) {
		t.Fatal("page boundaries")
	}
	info, err := os.Stat(s.agentPath(a))
	must(err)
	t.Logf("history=%d pages=%d agent_file_bytes=%d", cp.HistoryThrough, len(r.Pages), info.Size())
	raw, err := s.ReadHistory(ctx, a, end-1, end+1)
	must(err)
	if len(raw) != 2 || raw[0].Seq != end || raw[1].Seq != end+1 {
		t.Fatal(raw)
	}
	fork := func(n history.Seq) *record {
		b := protocol.AgentRef{WorkspaceID: "ws", AgentID: protocol.AgentID(fmt.Sprintf("b%d", n))}
		must(s.Fork(ctx, b, a.AgentID, replyID(a, n)))
		child, err := s.read(ctx, b)
		must(err)
		tail, err := s.ReadHistory(ctx, b, n-1, n)
		must(err)
		if len(tail) != 1 || tail[0].Seq != n {
			t.Fatal(n, tail)
		}
		must(s.resolveSnapshot(ctx, child))
		return child
	}
	if fork(end - 1).Pages[0].Key == r.Pages[0].Key {
		t.Fatal("leaked future page")
	}
	if fork(end).Pages[0].Key != r.Pages[0].Key {
		t.Fatal("complete page not shared")
	}
	must(os.Remove(s.objectPath("ws", r.Pages[0].Key)))
	child := fork(end + 3)
	if child.Checkpoint.ContextSummary != "page one" || child.Pages[0].Key != r.Pages[0].Key {
		t.Fatal("snapshot or shared page lost")
	}
	active, err := s.ReadActiveHistory(ctx, a, 0, cp.HistoryThrough, history.Ranges{{First: 2*end + 3, Last: 2*end + 3}, {First: 2*end + 7, Last: 2*end + 7}})
	must(err)
	if len(active) != 2 || active[0].Seq != 2*end+3 || active[1].Seq != 2*end+7 {
		t.Fatal(active)
	}
	if _, err = s.ReadHistory(ctx, a, 0, 1); err == nil {
		t.Fatal("missing page ignored")
	}
}
