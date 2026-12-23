package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestDispatchRecoveryPreservesClaimAndFences(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "store.json")
	write := func() storeprotocol.Session {
		store := openTestJSON(t, path)
		if _, err := store.RegisterExecutor(ctx, "admin", "node", "node"); err != nil {
			t.Fatal(err)
		}
		session, err := store.Attach(ctx, "node", "center-a")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.Submit(ctx, storeprotocol.JobSpec{ID: "job", ExecutorID: "node", ContentRef: "opaque"}); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Claim(ctx, session, "job", "dispatch"); err != nil {
			t.Fatal(err)
		}
		return session
	}
	prior := write()
	s := openTestJSON(t, path)
	current, err := s.Attach(ctx, "node", "center-b")
	if err != nil || current.Epoch <= prior.Epoch {
		t.Fatalf("reattach = %+v, %v", current, err)
	}
	if err := s.CheckOffer(ctx, prior, "job", "dispatch"); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("stale offer = %v", err)
	}
	if _, err := s.Claim(ctx, current, "job", "replacement"); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("claim after recovery = %v", err)
	}
	if job, err := s.Job(ctx, "job"); err != nil || job.State != storeprotocol.ResultUnknown || job.DispatchID != "dispatch" {
		t.Fatalf("recovered job = %+v, %v", job, err)
	}
}

func TestDeadlineSurvivesRestartWithoutReconnect(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.json")
	start := time.Date(2030, 1, 2, 3, 4, 0, 0, time.UTC)
	s := openTestJSON(t, path)
	s.now = func() time.Time { return start }
	if _, err := s.RegisterExecutor(ctx, "admin", "node", "node"); err != nil {
		t.Fatal(err)
	}
	session, err := s.Attach(ctx, "node", "first")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"accepted", "queued"} {
		if _, err := s.Submit(ctx, storeprotocol.JobSpec{ID: id, ExecutorID: "node", ContentRef: "opaque"}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.Claim(ctx, session, id, "dispatch-"+id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Acknowledge(ctx, session, "accepted", "dispatch-accepted"); err != nil {
		t.Fatal(err)
	}
	s = openTestJSON(t, path)
	s.now = func() time.Time { return start.Add(resultTimeout) }
	if err := s.CheckOffer(ctx, session, "queued", "dispatch-queued"); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("expired offer: %v", err)
	}
	if n, err := s.Expire(ctx); n != 2 || err != nil {
		t.Fatalf("expired %d, %v", n, err)
	}
	if n, err := s.Expire(ctx); n != 0 || err != nil {
		t.Fatalf("expired again %d, %v", n, err)
	}
	got, err := s.Job(ctx, "accepted")
	if err != nil || got.State != storeprotocol.ResultUnknown {
		t.Fatalf("expired job = %+v, %v", got, err)
	}
	if _, err := s.Claim(ctx, session, "accepted", "retry"); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("claim after expiry: %v", err)
	}
}

func TestDetachFencesButStaleDetachDoesNotAffectReplacement(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.json")
	s := openTestJSON(t, path)
	if _, err := s.RegisterExecutor(ctx, "admin", "node", "node"); err != nil {
		t.Fatal(err)
	}
	a, err := s.Attach(ctx, "node", "a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := s.Attach(ctx, "node", "b")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Detach(ctx, a); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Submit(ctx, storeprotocol.JobSpec{ID: "job", ExecutorID: "node", ContentRef: "opaque"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(ctx, b, "job", "claim"); err != nil {
		t.Fatal(err)
	}
	if err := s.Detach(ctx, b); err != nil {
		t.Fatal(err)
	}
	s = openTestJSON(t, path)
	if _, err := s.PendingFor(ctx, b, 1); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("closed session = %v", err)
	}
	if got, err := s.Job(ctx, "job"); got.State != storeprotocol.ResultUnknown || err != nil {
		t.Fatalf("closed job = %+v, %v", got, err)
	}
}
