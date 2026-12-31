package store

import (
	"errors"
	"testing"
	"time"

	sp "github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestTenantProfilesAndUsage(t *testing.T) {
	s, q := usageFixture(t)
	ctx := t.Context()
	other := q.Owner
	other.Issuer = "https://different.example"
	if _, err := s.CreateWorkspace(ctx, other, "second"); err != nil {
		t.Fatal(err)
	}
	create := sp.ChatAgentCreateRequest{Owner: other, WorkspaceID: "second", AgentID: "same", Name: "bot", ProfileID: "mine"}
	ownerP := sp.StoredProfile{LLMProfile: sp.LLMProfile{ID: "mine", Model: sp.AstraModel}, Sealed: make([]byte, 48)}
	if _, err := s.Profiles(ctx, sp.ProfileQuery{Owner: q.Owner, Save: &ownerP}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAgentWithProfile(ctx, create); !errors.Is(err, sp.ErrNotFound) {
		t.Fatal(err)
	}
	otherP := ownerP
	otherP.Model = sp.DeepSeekFlashModel
	if _, err := s.Profiles(ctx, sp.ProfileQuery{Owner: other, Save: &otherP}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateAgentWithProfile(ctx, create); err != nil {
		t.Fatal(err)
	}
	create.WorkspaceID, create.Owner = "ws", q.Owner
	if _, err := s.CreateAgentWithProfile(ctx, create); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Profiles(ctx, sp.ProfileQuery{Owner: q.Owner, Save: &otherP}); !errors.Is(err, sp.ErrConflict) {
		t.Fatal(err)
	}
	s, err := OpenJSON(s.path)
	if err != nil {
		t.Fatal(err)
	}
	q.AgentID = "same"
	sel := sp.ProfileQuery{Worker: "node", Ref: q.ChatRef, Owner: other}
	got, err := s.Profiles(ctx, sel)
	if err != nil || got.Owner != q.Owner || got.Selected == nil || got.Selected.Model != sp.AstraModel {
		t.Fatal(err, got)
	}
	sel.Worker = "wrong"
	if _, err = s.Profiles(ctx, sel); !errors.Is(err, sp.ErrFenced) {
		t.Fatal(err)
	}
	cached := int64(7)
	r := sp.UsageRecord{ChatRef: q.ChatRef, ID: "r1", Model: sp.AstraModel, Attempt: 1, Created: time.Now().UTC(), Total: 12, Input: 10, Output: 2, Cached: &cached, Purpose: "inference", Status: "completed"}
	if _, err = s.Usage(ctx, sp.UsageQuery{Worker: "node", Record: &r}); err != nil {
		t.Fatal(err)
	}
	report, err := s.Usage(ctx, sp.UsageQuery{Owner: q.Owner})
	if err != nil || report.Input != 10 || report.Output != 2 || report.Workspaces["ws"].Cached != 7 || report.Agents["ws/same"].Total != 12 {
		t.Fatal(err, report)
	}
	report, err = s.Usage(ctx, sp.UsageQuery{Owner: other})
	if err != nil || report.Total != 0 || len(report.Workspaces) > 0 {
		t.Fatal(err, report)
	}
}
