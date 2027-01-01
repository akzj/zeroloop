package store

import (
	"errors"
	"sync"
	"testing"

	sp "github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestArchiveSurvivesRestartAndPreservesMailbox(t *testing.T) {
	s, q := usageFixture(t)
	ctx := t.Context()
	// A workspace created before lifecycle metadata existed upgrades on read.
	ws, err := s.readWorkspace("ws")
	if err != nil {
		t.Fatal(err)
	}
	old := ws.Agents["a"]
	old.Lifecycle = ""
	ws.Agents["a"] = old
	if err := s.saveWorkspace(ws); err != nil {
		t.Fatal(err)
	}
	request := sp.LifecycleRequest{Owner: q.Owner, ChatRef: q.ChatRef, Archive: true}
	foreign := request
	foreign.Owner.ID = "other"
	if _, err := s.ChangeLifecycle(ctx, foreign); !errors.Is(err, sp.ErrNotFound) {
		t.Fatal(err)
	}
	if _, err := s.CreateAgent(ctx, q.Owner, "ws", "b", "other"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendMessage(ctx, q.Owner, sp.ChatMessage{WorkspaceID: "ws", AgentID: "a", ID: "reply", Kind: sp.ChatAssistant, Images: testChatRef(sp.ChatAssistant)}); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			a, err := s.ChangeLifecycle(ctx, request)
			if err != nil || a.LifecycleVersion != 1 || a.Lifecycle != sp.Archiving {
				t.Errorf("%+v %v", a, err)
			}
		})
	}
	wg.Wait()
	s, err = OpenJSON(s.path)
	if err != nil {
		t.Fatal(err)
	}
	for _, msg := range []sp.ChatMessage{
		{WorkspaceID: "ws", AgentID: "a", ID: "new", Kind: sp.ChatUser, Images: testChatRef(sp.ChatUser)},
		{WorkspaceID: "ws", AgentID: "b", ID: "out", Kind: sp.ChatUser, FromAgent: "a", PeerDepth: 1, Text: "out"},
		{WorkspaceID: "ws", AgentID: "a", ID: "peer", Kind: sp.ChatUser, FromAgent: "b", PeerDepth: 1, Text: "in"},
	} {
		if _, err := s.AppendMessage(ctx, q.Owner, msg); !errors.Is(err, sp.ErrConflict) {
			t.Fatal(err)
		}
	}
	if _, err = s.AppendMessage(ctx, q.Owner, sp.ChatMessage{WorkspaceID: "ws", AgentID: "b", ID: "other", Kind: sp.ChatUser, Images: testChatRef(sp.ChatUser)}); err != nil {
		t.Fatal(err)
	}
	inbox := sp.InboxRequest{WorkerID: "node"}
	for range 2 {
		batch, err := s.NextInbox(ctx, inbox)
		if err != nil || len(batch) != 1 || batch[0].Lifecycle != "archive" || batch[0].WorkspaceSeq != 1 {
			t.Fatal(batch, err)
		}
	}
	ack := sp.InboxReceipt{WorkerID: "node", WorkspaceID: "ws", Through: 1, LifecycleAgent: "a"}
	for range 2 {
		if _, err = s.AcknowledgeInbox(ctx, ack); err != nil {
			t.Fatal(err)
		}
	}
	batch, err := s.NextInbox(ctx, inbox)
	if err != nil || len(batch) != 2 || batch[0].ID != "chat:in" || batch[1].AgentID != "b" || batch[1].WorkspaceSeq != 2 {
		t.Fatal(batch, err)
	}
	if _, err = s.CreateAgentWithProfile(ctx, sp.ChatAgentCreateRequest{Owner: q.Owner, WorkspaceID: "ws", AgentID: "child", Name: "branch", Branch: &sp.BranchPoint{AgentID: "a", MessageID: "reply"}}); err != nil {
		t.Fatal(err)
	}
	history, err := s.ListMessages(ctx, q.Owner, "ws", "child", 10)
	if err != nil || len(history) != 2 || history[1].ID != "reply" {
		t.Fatal(history, err)
	}
	route, err := s.ResolveWorkspaceContext(ctx, q.Owner, "ws")
	if err != nil || len(route.Agents) != 2 || len(route.Inactive) != 1 || route.Inactive[0] != "a" {
		t.Fatal(route, err)
	}
	request.Archive = false
	a, err := s.ChangeLifecycle(ctx, request)
	if err != nil || a.Lifecycle != sp.Restoring || a.LifecycleVersion != 2 {
		t.Fatal(a, err)
	}
	if _, err = s.AcknowledgeInbox(ctx, ack); !errors.Is(err, sp.ErrConflict) {
		t.Fatal("stale ack", err)
	}
	ack.Through = 2
	if _, err = s.AcknowledgeInbox(ctx, ack); err != nil {
		t.Fatal(err)
	}
	request.Archive = true
	request.Expected = new(uint64)
	if _, err = s.ChangeLifecycle(ctx, request); !errors.Is(err, sp.ErrConflict) {
		t.Fatal("stale archive", err)
	}
}

func TestArchivePageIsolation(t *testing.T) {
	s, q := usageFixture(t)
	ctx := t.Context()
	for _, id := range []string{"one", "two"} {
		if _, err := s.CreateWorkspace(ctx, q.Owner, id); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateAgent(ctx, q.Owner, id, "bot", "agent"); err != nil {
			t.Fatal(err)
		}
		a, err := s.ChangeLifecycle(ctx, sp.LifecycleRequest{Owner: q.Owner, ChatRef: sp.ChatRef{WorkspaceID: id, AgentID: "bot"}, Archive: true})
		if err != nil || a.Lifecycle != sp.Archived || a.ArchivedAt == nil {
			t.Fatal(a, err)
		}
	}
	search := sp.ArchiveQuery{Owner: q.Owner, Search: "BoT", Limit: 1}
	first, err := s.ArchivedAgents(ctx, search)
	if err != nil || first.Total != 2 || len(first.Items) != 1 {
		t.Fatal(first, err)
	}
	search.Offset = 1
	second, err := s.ArchivedAgents(ctx, search)
	if err != nil || len(second.Items) != 1 || first.Items[0].WorkspaceID == second.Items[0].WorkspaceID {
		t.Fatal(second, err)
	}
	search.Offset = 0
	search.Workspace = "two"
	if p, err := s.ArchivedAgents(ctx, search); err != nil || p.Total != 1 || p.Items[0].WorkspaceID != "two" {
		t.Fatal(p, err)
	}
	search.Owner.ID = "other"
	if p, err := s.ArchivedAgents(ctx, search); err != nil || p.Total != 0 {
		t.Fatal(p, err)
	}
}
