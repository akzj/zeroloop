package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestChatOwnershipAndTranscript(t *testing.T) {
	path := filepath.Join(t.TempDir(), "registry.json")
	s, err := OpenJSON(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	owner := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-a"}
	other := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-b"}

	ws, err := s.CreateWorkspace(ctx, owner, "ws1")
	if err != nil || ws.ID != "ws1" {
		t.Fatalf("create workspace: %+v %v", ws, err)
	}
	if _, err := s.CreateWorkspace(ctx, owner, "ws1"); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("dup workspace: %v", err)
	}
	if _, err := s.CreateAgent(ctx, other, "ws1", "agent", "bot"); !errors.Is(err, storeprotocol.ErrNotFound) {
		t.Fatalf("foreign create agent: %v", err)
	}
	agent, err := s.CreateAgent(ctx, owner, "ws1", "agent", "bot")
	if err != nil || agent.ID != "agent" {
		t.Fatalf("create agent: %+v %v", agent, err)
	}

	userMsg, err := s.AppendMessage(ctx, owner, storeprotocol.ChatMessage{WorkspaceID: "ws1", AgentID: "agent", ID: "m1", Kind: storeprotocol.ChatUser, Images: testChatRef(storeprotocol.ChatUser)})
	if err != nil || userMsg.ID == "" || userMsg.Author == nil || userMsg.Author.ID != "user-a" {
		t.Fatalf("user message: %+v %v", userMsg, err)
	}
	asst, err := s.AppendMessage(ctx, owner, storeprotocol.ChatMessage{WorkspaceID: "ws1", AgentID: "agent", ID: "m2", Kind: storeprotocol.ChatAssistant, Images: testChatRef(storeprotocol.ChatAssistant)})
	if err != nil || asst.Author != nil {
		t.Fatalf("assistant: %+v %v", asst, err)
	}
	if _, err := s.ListMessages(ctx, other, "ws1", "agent", 100); !errors.Is(err, storeprotocol.ErrNotFound) {
		t.Fatalf("foreign list: %v", err)
	}
	got, err := s.ListMessages(ctx, owner, "ws1", "agent", 100)
	if err != nil || len(got) != 2 || got[0].Text != "" || got[0].Images == nil || got[1].Kind != storeprotocol.ChatAssistant {
		t.Fatalf("list: %+v %v", got, err)
	}

	list, err := s.ListWorkspaces(ctx, owner)
	if err != nil || len(list) != 1 {
		t.Fatalf("list workspaces: %+v %v", list, err)
	}
	if foreign, err := s.ListWorkspaces(ctx, other); err != nil || len(foreign) != 0 {
		t.Fatalf("foreign workspaces: %+v %v", foreign, err)
	}

	reopened, err := OpenJSON(path)
	if err != nil {
		t.Fatal(err)
	}
	again, err := reopened.ListMessages(ctx, owner, "ws1", "agent", 100)
	if err != nil || len(again) != 2 {
		t.Fatalf("reopen: %+v %v", again, err)
	}
	q := storeprotocol.ChatMessageListRequest{Owner: owner, WorkspaceID: "ws1", AgentID: "agent", Limit: 1}
	page, err := reopened.MessagePage(ctx, q)
	if err != nil || page.Next != 2 || len(page.Messages) != 1 || page.Messages[0].ID != asst.ID {
		t.Fatalf("latest page: %+v %v", page, err)
	}
	q.After = new(int)
	for i, want := range []string{userMsg.ID, asst.ID} {
		page, err = reopened.MessagePage(ctx, q)
		if err != nil || page.Next != i+1 || len(page.Messages) != 1 || page.Messages[0].ID != want {
			t.Fatalf("page %d: %+v %v", i, page, err)
		}
		*q.After = page.Next
	}
}

func TestCreateAgentAssignsID(t *testing.T) {
	s, err := OpenJSON(filepath.Join(t.TempDir(), "registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	owner := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-a"}
	if _, err := s.CreateWorkspace(ctx, owner, "ws1"); err != nil {
		t.Fatal(err)
	}
	first, err := s.CreateAgent(ctx, owner, "ws1", "", "bot")
	if err != nil || !validID.MatchString(first.ID) || first.Name != "bot" {
		t.Fatalf("generated agent: %+v %v", first, err)
	}
	second, err := s.CreateAgent(ctx, owner, "ws1", "", "bot")
	if err != nil || second.ID == first.ID {
		t.Fatalf("second generated agent: %+v %v", second, err)
	}
}

func testChatRef(kind centerprotocol.ChatKind) *centerprotocol.ImageRef {
	return &centerprotocol.ImageRef{Direction: kind, Format: centerprotocol.SealedMessageFormat, Version: "0123456789abcdef0123456789abcdef", Wrapped: "d3JhcHBlZA==", Digest: centerprotocol.ImageDigest(make([]byte, 48))}
}

func TestAccessDirectory(t *testing.T) {
	s, err := OpenJSON(filepath.Join(t.TempDir(), "registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for i := 0; i <= policyPageSize; i++ {
		id := fmt.Sprintf("ws%03d", i)
		owner := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: id}
		if _, err := s.CreateWorkspace(ctx, owner, id); err != nil {
			t.Fatal(err)
		}
		if i == 0 || i == policyPageSize {
			if _, err := s.CreateAgent(ctx, owner, id, "agent", "bot"); err != nil {
				t.Fatal(err)
			}
		}
	}
	p, err := s.AccessDirectory(ctx, storeprotocol.LookupRequest{})
	if err != nil || len(p.Items) != policyPageSize || p.Next != p.Items[policyPageSize-1].ID || p.Items[1].Owner.ID != p.Items[1].ID {
		t.Fatalf("page: %+v %v", p, err)
	}
	last, err := s.AccessDirectory(ctx, storeprotocol.LookupRequest{Key: p.Next})
	if err != nil || len(last.Items) != 1 || last.Next != "" || last.Items[0].Owner.ID != last.Items[0].ID {
		t.Fatalf("last: %+v %v", last, err)
	}
	if _, err := s.AccessDirectory(ctx, storeprotocol.LookupRequest{Key: "../"}); !errors.Is(err, storeprotocol.ErrInvalid) {
		t.Fatal(err)
	}
}
