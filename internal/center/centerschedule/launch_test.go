package centerschedule

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestAuthorizeLaunchFailsClosedAfterRevoke(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	store, err := storeimpl.OpenJSON(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	req := centerpolicy.Request{
		User:        centerpolicy.Subject{Issuer: "https://issuer.fixture", ID: "user-a"},
		WorkspaceID: "ws", AgentID: "agent", ExecutorID: "node-a", Operation: "uptime",
	}
	if _, err := store.RegisterExecutor(ctx, "operator", "node-a", "node-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ChangePolicyGrant(ctx, storeprotocol.PolicyGrantChange{Action: storeprotocol.PolicyCreate, Grant: storeprotocol.Grant{Request: req, UserAllows: true, AgentAllows: true, ExecutorAllows: true}}); err != nil {
		t.Fatal(err)
	}
	s := Scheduler{CenterID: "center-a", Store: store, Authority: store}
	c, err := s.Attach(ctx, "node-a", 2)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := s.Submit(ctx, storeprotocol.JobSpec{ID: "job", ExecutorID: "node-a", ContentRef: "ref", Authorization: req}); err != nil {
		t.Fatal(err)
	}
	found, err := c.ReconcileOne(ctx)
	if err != nil || !found {
		t.Fatalf("claim: %v found=%v", err, found)
	}
	var offer Offer
	if err := c.WriteNext(ctx, func(o Offer) error { offer = o; return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Acknowledge(ctx, offer.JobID, offer.DispatchID); err != nil {
		t.Fatal(err)
	}
	if _, err := c.AuthorizeLaunch(ctx, offer.JobID, offer.DispatchID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RevokeExecutor(ctx, "operator", "node-a"); err != nil {
		t.Fatal(err)
	}
	if _, err := c.AuthorizeLaunch(ctx, offer.JobID, offer.DispatchID); !errors.Is(err, centerpolicy.ErrDenied) {
		t.Fatalf("expected denied after revoke, got %v", err)
	}
}

func TestAuthorizeLaunchUnavailableWithoutAuthority(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	store, err := storeimpl.OpenJSON(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	req := centerpolicy.Request{
		User:        centerpolicy.Subject{Issuer: "https://issuer.fixture", ID: "user-a"},
		WorkspaceID: "ws", AgentID: "agent", ExecutorID: "node-a", Operation: "uptime",
	}
	if _, err := store.RegisterExecutor(ctx, "operator", "node-a", "node-a"); err != nil {
		t.Fatal(err)
	}
	s := Scheduler{CenterID: "center-a", Store: store} // no Authority
	c, err := s.Attach(ctx, "node-a", 2)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if _, err := store.Submit(ctx, storeprotocol.JobSpec{ID: "job", ExecutorID: "node-a", ContentRef: "ref", Authorization: req}); err != nil {
		t.Fatal(err)
	}
	found, err := c.ReconcileOne(ctx)
	if err != nil || !found {
		t.Fatalf("claim: %v found=%v", err, found)
	}
	var offer Offer
	if err := c.WriteNext(ctx, func(o Offer) error { offer = o; return nil }); err != nil {
		// WriteNext also checks auth when Authority is nil and request is set → denied
		if !errors.Is(err, centerpolicy.ErrDenied) {
			t.Fatalf("write: %v", err)
		}
		return
	}
	if _, err := c.AuthorizeLaunch(ctx, offer.JobID, offer.DispatchID); !errors.Is(err, centerpolicy.ErrDenied) && !errors.Is(err, centerpolicy.ErrUnavailable) {
		t.Fatalf("expected fail-closed, got %v", err)
	}
}
