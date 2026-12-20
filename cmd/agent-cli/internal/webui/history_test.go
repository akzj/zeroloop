package webui

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/checkpoint"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/apphost"
	"github.com/akzj/zeroloop/jsonstore"
	"github.com/akzj/zeroloop/protocol"
)

func TestHistoryRequestPinsAgentEvenWhenAnotherIsActive(t *testing.T) {
	ctx := t.Context()
	store, err := jsonstore.Open(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateWorkspace(ctx, "ws"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []protocol.AgentID{"a", "b"} {
		ref := protocol.AgentRef{WorkspaceID: "ws", AgentID: id}
		if err := store.CreateAgent(ctx, ref, checkpoint.Checkpoint{}); err != nil {
			t.Fatal(err)
		}
		_, err := store.Commit(ctx, ref, 1, checkpoint.Checkpoint{HistoryThrough: 1}, []protocol.Message{{
			Kind: protocol.ExternalEvent, Payload: agentcli.MarshalRecvFrom(agentcli.UserID, string(id)+" only"),
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
	s := &Server{App: &apphost.App{Store: store, Workspace: "ws", Agent: protocol.AgentRef{WorkspaceID: "ws", AgentID: "b"}}}
	result, err := s.handle(ctx, "history", json.RawMessage(`{"agent_id":"a"}`))
	if err != nil {
		t.Fatal(err)
	}
	h, ok := result.(agentHistory)
	if !ok || h.AgentID != "a" || len(h.History) != 1 || h.History[0].Text != "a only" {
		t.Fatalf("scoped history = %+v", result)
	}
	result, err = s.handle(ctx, "history", nil)
	if err != nil {
		t.Fatal(err)
	}
	legacy, ok := result.([]apphost.HistoryItem)
	if !ok || len(legacy) != 1 || legacy[0].Text != "b only" {
		t.Fatalf("legacy history = %+v", result)
	}
	if _, err := s.handle(ctx, "history", json.RawMessage(`{"agent_id":"missing"}`)); !errors.Is(err, protocol.ErrNotFound) {
		t.Fatalf("unknown explicit agent must not fall back to active: %v", err)
	}
}
