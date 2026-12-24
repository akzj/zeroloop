package store

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestAgentEventsResumeDurablePages(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "store.json")
	j := openTestJSON(t, path)
	owner := centerpolicy.Subject{Issuer: "https://fixture.test", ID: "owner"}
	ref := storeprotocol.ChatRef{WorkspaceID: "ws", AgentID: "agent"}
	if _, err := j.CreateWorkspace(ctx, owner, ref.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	if _, err := j.CreateAgent(ctx, owner, ref.WorkspaceID, ref.AgentID, "assistant"); err != nil {
		t.Fatal(err)
	}
	// Simulate a lost notification by leaving the publisher mailbox full.
	hints := make(chan centerprotocol.AgentHint, 1)
	j.SetAgentHints(hints)
	for _, id := range []string{"first", "second"} {
		if _, err := j.AppendMessage(ctx, owner, storeprotocol.ChatMessage{
			WorkspaceID: ref.WorkspaceID, AgentID: ref.AgentID, ID: id, Kind: storeprotocol.ChatAssistant, Text: id,
		}); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case h := <-hints:
		if h.Type != centerprotocol.MessageCreated || h.WorkspaceID != ref.WorkspaceID || h.AgentID != ref.AgentID {
			t.Fatalf("hint: %+v", h)
		}
	default:
		t.Fatal("missing committed message hint")
	}
	// Persisted transcript cursors remain valid.
	j = openTestJSON(t, path)
	after := 1
	q := centerprotocol.AgentEventsRequest{Owner: owner, Ref: ref, After: &after}
	events, err := j.ReadAgentEvents(ctx, q)
	if err != nil || events.Page == nil || events.Page.Next != 2 || len(events.Page.Messages) != 1 || events.Page.Messages[0].ID != "second" ||
		events.Tools == nil || len(*events.Tools) != 0 {
		t.Fatalf("resume = %+v, %v", events, err)
	}
	after = 3
	if _, err := j.ReadAgentEvents(ctx, q); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("future cursor = %v", err)
	}

	after = 2
	q.ToolsVersion = events.ToolsVersion
	unchanged, err := j.ReadAgentEvents(ctx, q)
	if err != nil || unchanged.Page != nil || unchanged.Tools != nil {
		t.Fatalf("unchanged: %+v %v", unchanged, err)
	}
}
