package jsonstore

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/protocol"
)

func TestModelStatePublication(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	s, err := Open(dir)
	must(err)
	a := protocol.AgentRef{WorkspaceID: "ws", AgentID: "parent"}
	must(s.CreateWorkspace(ctx, "ws"))
	payload, err := json.Marshal(string(bytes.Repeat([]byte("private-cursor"), 80000)))
	must(err)
	cp := checkpoint.Checkpoint{State: checkpoint.Idle, ModelState: payload}
	must(s.CreateAgent(ctx, a, cp))
	raw, err := os.ReadFile(s.agentPath(a))
	must(err)
	if bytes.Contains(raw, []byte("private-cursor")) || len(raw) > 1024 {
		t.Fatal("inline state", len(raw))
	}
	t.Logf("model_bytes=%d agent_file_bytes=%d", len(payload), len(raw))
	// A staged but unpublished version must not displace the committed state.
	r, err := s.read(ctx, a)
	must(err)
	old := *r.Model
	r.Revision++
	r.Checkpoint.ModelState = []byte(`"uncommitted"`)
	must(s.stageModel(ctx, r))
	keys := &testWorkspaceKeys{keys: map[string][]byte{}}
	s, err = OpenEncrypted(ctx, dir, keys, true)
	must(err)
	path := s.modelPath(a, old.Slot)
	raw, err = os.ReadFile(path)
	must(err)
	if bytes.Contains(raw, []byte("private-cursor")) {
		t.Fatal("model state not encrypted")
	}
	runtime, err := s.LoadRuntime(ctx, a)
	must(err)
	if len(runtime.Checkpoint.ModelState) != 0 {
		t.Fatal("runtime read loaded model")
	}
	runtime.Checkpoint.State = checkpoint.Stopped
	_, err = s.Commit(ctx, a, runtime.Revision, runtime.Checkpoint, nil)
	must(err)
	r, err = s.read(ctx, a)
	must(err)
	if *r.Model != old {
		t.Fatal("state rewritten by stop")
	}
	full, err := s.Load(ctx, a)
	must(err)
	if !bytes.Equal(full.Checkpoint.ModelState, payload) {
		t.Fatal("lost committed state")
	}
	cp = full.Checkpoint
	cp.ModelState = []byte(`{"new":true}`)
	cp.HistoryThrough = 1
	_, err = s.Commit(ctx, a, full.Revision, cp, []protocol.Message{{Kind: protocol.AssistantMessage, Payload: []byte(`"reply"`)}})
	must(err)
	if _, err = os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("old slot still present")
	}
	b := protocol.AgentRef{WorkspaceID: "ws", AgentID: "child"}
	must(s.Fork(ctx, b, "parent", replyID(a, 1)))
	child, err := s.Load(ctx, b)
	must(err)
	if len(child.Checkpoint.ModelState) != 0 {
		t.Fatal("parent continuation inherited")
	}
	s, err = OpenEncrypted(ctx, dir, keys, false)
	must(err)
	full, err = s.Load(ctx, a)
	must(err)
	if !bytes.Equal(full.Checkpoint.ModelState, cp.ModelState) {
		t.Fatal("wrong recovered state")
	}
	r, err = s.read(ctx, a)
	must(err)
	path = s.modelPath(a, r.Model.Slot)
	// A missing slot cannot silently reset model input or block control.
	must(os.Remove(path))
	if _, err = s.Load(ctx, a); err == nil {
		t.Fatal("missing model accepted")
	}
	runtime, err = s.LoadRuntime(ctx, a)
	must(err)
	_, err = s.Commit(ctx, a, runtime.Revision, runtime.Checkpoint, nil)
	must(err)
	must(s.write(ctx, "ws", path, modelRecord{Ref: a, Revision: old.Revision, State: cp.ModelState}))
	if _, err = s.Load(ctx, a); err == nil {
		t.Fatal("stale generation accepted")
	}
	cp = full.Checkpoint
	cp.ContextVersion++
	cp.ModelState = nil
	cp.ContextSummary = "new context"
	_, err = s.Commit(ctx, a, runtime.Revision+1, cp, nil)
	must(err)
	full, err = s.Load(ctx, a)
	must(err)
	if len(full.Checkpoint.ModelState) != 0 || full.Checkpoint.ContextSummary != "new context" {
		t.Fatal("failed reset")
	}
}
