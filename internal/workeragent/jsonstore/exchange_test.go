package jsonstore

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/akzj/zeroloop/pkg/engine/checkpoint"
	"github.com/akzj/zeroloop/protocol"
)

func TestExchangePublicationAndRecovery(t *testing.T) {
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
	secret, _ := json.Marshal(string(bytes.Repeat([]byte("debug-secret"), 100000)))
	cp.LastExchange = &checkpoint.ModelExchange{Request: secret}
	cp.HistoryThrough = 1
	_, err = s.Commit(ctx, a, 1, cp, []protocol.Message{{Kind: protocol.AssistantMessage, Payload: []byte(`"test"`)}})
	must(err)
	r, err := s.read(ctx, a)
	must(err)
	active := s.exchangePath(a, r.ExchangeSlot)
	raw, err := os.ReadFile(s.agentPath(a))
	must(err)
	if bytes.Contains(raw, []byte("debug-secret")) || len(raw) > 2048 {
		t.Fatal("payload in agent file", len(raw))
	}
	t.Logf("exchange_bytes=%d agent_file_bytes=%d", len(secret), len(raw))
	// Interrupt between writing the inactive slot and publishing the agent.
	r.Checkpoint.LastExchange = &checkpoint.ModelExchange{Request: []byte(`"uncommitted"`)}
	must(s.stageExchange(ctx, r))
	keys := &testWorkspaceKeys{keys: map[string][]byte{}}
	s, err = OpenEncrypted(ctx, dir, keys, true)
	must(err)
	raw, err = os.ReadFile(active)
	must(err)
	if bytes.Contains(raw, []byte("debug-secret")) {
		t.Fatal("unencrypted exchange")
	}
	got, err := s.LastExchange(ctx, a)
	must(err)
	if got == nil || !bytes.Equal(got.Request, secret) {
		t.Fatal("wrong exchange after interrupted write")
	}
	child := protocol.AgentRef{WorkspaceID: "ws", AgentID: "child"}
	must(s.Fork(ctx, child, "a", replyID(a, 1)))
	got, err = s.LastExchange(ctx, child)
	must(err)
	if got != nil {
		t.Fatal("inherited exchange")
	}
	record, err := s.Load(ctx, a)
	must(err)
	record.Checkpoint.LastExchange = &checkpoint.ModelExchange{Request: []byte(`"new"`)}
	_, err = s.Commit(ctx, a, record.Revision, record.Checkpoint, nil)
	must(err)
	if _, err = os.Stat(active); !os.IsNotExist(err) {
		t.Fatal("old slot still present", err)
	}
	s, err = OpenEncrypted(ctx, dir, keys, false)
	must(err)
	got, err = s.LastExchange(ctx, a)
	must(err)
	if got == nil || string(got.Request) != `"new"` {
		t.Fatal("wrong slot")
	}
	r, err = s.read(ctx, a)
	must(err)
	must(os.Remove(s.exchangePath(a, r.ExchangeSlot)))
	_, err = s.Load(ctx, a)
	must(err)
	_, err = s.Commit(ctx, a, r.Revision, r.Checkpoint, nil)
	must(err)
	if _, err = s.LastExchange(ctx, a); err == nil {
		t.Fatal("expected diagnostic read error")
	}
}
