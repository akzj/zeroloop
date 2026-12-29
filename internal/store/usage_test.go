package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	sp "github.com/akzj/zeroloop/internal/storeprotocol"
)

func usageFixture(t *testing.T) (*JSON, sp.UsageQuery) {
	t.Helper()
	ctx := t.Context()
	s, err := OpenJSON(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	owner := centerpolicy.Subject{Issuer: "https://example.test", ID: "owner"}
	if _, err = s.CreateWorkspace(ctx, owner, "ws"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.CreateAgent(ctx, owner, "ws", "a", "agent"); err != nil {
		t.Fatal(err)
	}
	if _, err = s.RegisterWorker(ctx, "node", [32]byte{1}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.AppendMessage(ctx, owner, sp.ChatMessage{ID: "in", WorkspaceID: "ws", AgentID: "a", Kind: sp.ChatUser, Images: testChatRef(sp.ChatUser)}); err != nil {
		t.Fatal(err)
	}
	if _, err = s.NextInbox(ctx, sp.InboxRequest{WorkerID: "node"}); err != nil {
		t.Fatal(err)
	}
	return s, sp.UsageQuery{Owner: owner, ChatRef: sp.ChatRef{WorkspaceID: "ws", AgentID: "a"}}
}
func TestUsageReplay(t *testing.T) {
	s, q := usageFixture(t)
	r := sp.UsageRecord{ChatRef: q.ChatRef, ID: "first", Model: "fixture", Attempt: 2, Created: time.Now().UTC(), Total: 11, Input: 10, Output: 1, Purpose: "selection", Status: "completed"}
	if _, err := s.Usage(t.Context(), sp.UsageQuery{Worker: "other", Record: &r}); !errors.Is(err, sp.ErrFenced) {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := s.Usage(t.Context(), sp.UsageQuery{Worker: "node", Record: &r}); err != nil {
			t.Fatal(err)
		}
		reopened, err := OpenJSON(s.path)
		if err != nil {
			t.Fatal(err)
		}
		s = reopened
	}
	got, err := s.Usage(t.Context(), q)
	if err != nil || got.Lifetime.Total != 11 || got.Lifetime.Retries != 1 || got.Lifetime.Compactions != 1 {
		t.Fatal(got, err)
	}
	q.Owner.ID = "other"
	if _, err := s.Usage(t.Context(), q); !errors.Is(err, sp.ErrNotFound) {
		t.Fatal(err)
	}
}

func TestBudgetScopeAndMidnight(t *testing.T) {
	s, q := usageFixture(t)
	ctx := t.Context()
	now := time.Date(2026, 1, 2, 15, 59, 59, 0, time.UTC)
	b := sp.BudgetQuery{BudgetRequest: sp.BudgetRequest{ChatRef: q.ChatRef, RunStarted: now}, Owner: q.Owner, Set: &sp.Budget{DailyTokens: 11, RunTokens: 20}}
	if _, err := s.Budget(ctx, b); err != nil {
		t.Fatal(err)
	}
	b.Worker = "node"
	if _, err := s.Budget(ctx, b); !errors.Is(err, sp.ErrFenced) {
		t.Fatal(err)
	}
	b.Set = nil
	b.Worker = "other"
	if _, err := s.Budget(ctx, b); !errors.Is(err, sp.ErrFenced) {
		t.Fatal(err)
	}
	r := sp.UsageRecord{ChatRef: q.ChatRef, ID: "r", Created: now, RunStarted: now, Attempt: 1, Model: "mock", Purpose: "intent", Status: "completed", Total: 11}
	if _, err := s.Usage(ctx, sp.UsageQuery{Worker: "node", Record: &r}); err != nil {
		t.Fatal(err)
	}
	s, err := OpenJSON(s.path)
	if err != nil {
		t.Fatal(err)
	}
	b.Worker = "node"
	s.now = func() time.Time { return now }
	v, err := s.Budget(ctx, b)
	if err != nil || v.AgentToday.Total != 11 || v.WorkspaceToday.Total != 11 || v.Agent.RunTokens != 20 || v.ResetAt.Sub(now) != time.Second {
		t.Fatal(v, err)
	}
	now = now.Add(time.Second)
	v, err = s.Budget(ctx, b)
	if err != nil || v.AgentToday.Total != 0 || v.Run.Total != 11 {
		t.Fatal(v, err)
	}
}
