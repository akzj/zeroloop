package store

import (
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/store/storetest"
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
		if _, err := store.SubmitSealedJob(ctx, storetest.Submission(storeprotocol.JobSpec{ID: "job", ExecutorID: "node", ContentRef: "opaque", Authorization: storetest.Grant(t, store, "node")})); err != nil {
			t.Fatal(err)
		}
		if _, err := store.PrepareDispatch(ctx, storeprotocol.DispatchRequest{Session: session, DispatchID: "dispatch"}); err != nil {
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
	if _, err := s.PrepareDispatch(ctx, storeprotocol.DispatchRequest{Session: prior, DispatchID: "old-dispatch"}); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("stale offer = %v", err)
	}
	if _, err := s.PrepareDispatch(ctx, storeprotocol.DispatchRequest{Session: current, DispatchID: "replacement"}); !errors.Is(err, storeprotocol.ErrNotFound) {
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
	auth := storetest.Grant(t, s, "node")
	for _, id := range []string{"accepted", "queued"} {
		if _, err := s.SubmitSealedJob(ctx, storetest.Submission(storeprotocol.JobSpec{ID: id, ExecutorID: "node", ContentRef: id + "-content", Authorization: auth})); err != nil {
			t.Fatal(err)
		}
		if _, err := s.PrepareDispatch(ctx, storeprotocol.DispatchRequest{Session: session, DispatchID: "dispatch-" + id}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Acknowledge(ctx, session, "accepted", "dispatch-accepted"); err != nil {
		t.Fatal(err)
	}
	s = openTestJSON(t, path)
	s.now = func() time.Time { return start.Add(resultTimeout) }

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
	if _, err := s.PrepareDispatch(ctx, storeprotocol.DispatchRequest{Session: session, DispatchID: "retry"}); !errors.Is(err, storeprotocol.ErrNotFound) {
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
	if _, err := s.SubmitSealedJob(ctx, storetest.Submission(storeprotocol.JobSpec{ID: "job", ExecutorID: "node", ContentRef: "opaque", Authorization: storetest.Grant(t, s, "node")})); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PrepareDispatch(ctx, storeprotocol.DispatchRequest{Session: b, DispatchID: "claim"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Detach(ctx, b); err != nil {
		t.Fatal(err)
	}
	s = openTestJSON(t, path)
	if _, err := s.PrepareDispatch(ctx, storeprotocol.DispatchRequest{Session: b, DispatchID: "retry"}); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("closed session = %v", err)
	}
	if got, err := s.Job(ctx, "job"); got.State != storeprotocol.ResultUnknown || err != nil {
		t.Fatalf("closed job = %+v, %v", got, err)
	}
}
