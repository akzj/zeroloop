package centerschedule

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerstore"
)

func TestTwoCentersReconcileLostHintAndFenceOldConnection(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	lost := new(LocalNotify)
	a := Scheduler{CenterID: "center-a", Store: s, Notify: lost}
	b := Scheduler{CenterID: "center-b", Store: s}
	aOld := attach(t, a, "executor-a")

	// Nobody was subscribed when the only notification was sent.
	submit(t, a, "job-first")
	reconcile(t, aOld, true)
	bCurrent := attach(t, b, "executor-a")
	if err := aOld.WriteNext(ctx, func(Offer) error { t.Error("stale connection wrote offer"); return nil }); !errors.Is(err, centerstore.ErrFenced) {
		t.Fatalf("stale write error = %v", err)
	}
	if got, err := s.Job(ctx, "job-first"); err != nil || got.State != centerstore.ResultUnknown {
		t.Fatalf("old claim = %+v, %v", got, err)
	}
	reconcile(t, bCurrent, false)

	submit(t, a, "job-next")
	start := make(chan struct{})
	type attempt struct {
		ok  bool
		err error
	}
	attempts := make(chan attempt, 12)
	for range cap(attempts) {
		go func() {
			<-start
			ok, err := bCurrent.ReconcileOne(ctx)
			attempts <- attempt{ok, err}
		}()
	}
	close(start)
	var count int
	for range cap(attempts) {
		attempt := <-attempts
		if attempt.err != nil {
			t.Fatal(attempt.err)
		}
		if attempt.ok {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("successful reservations = %d", count)
	}
	offer := take(t, bCurrent)
	if offer.JobID != "job-next" || offer.ContentRef != "opaque-job-next" {
		t.Fatalf("unexpected offer: %+v", offer)
	}
	if state, err := bCurrent.Acknowledge(ctx, offer.JobID, offer.DispatchID); err != nil || state.State != centerstore.Accepted {
		t.Fatalf("ack = %+v, %v", state, err)
	}
	newOnA := attach(t, a, "executor-a")
	if _, err := bCurrent.Finish(ctx, offer.JobID, offer.DispatchID, centerstore.Result{}); !errors.Is(err, centerstore.ErrFenced) {
		t.Fatalf("old connection still completed result: %v", err)
	}
	other := attach(t, b, "executor-b")
	if _, err := other.Finish(ctx, offer.JobID, offer.DispatchID, centerstore.Result{}); !errors.Is(err, centerstore.ErrNotFound) {
		t.Fatalf("other executor completed result: %v", err)
	}
	if _, err := newOnA.Finish(ctx, offer.JobID, "wrong-dispatch", centerstore.Result{}); !errors.Is(err, centerstore.ErrConflict) {
		t.Fatalf("wrong dispatch completed result: %v", err)
	}
	result := centerstore.Result{ExitCode: 7, LogsRef: "encrypted-output"}
	for range 2 {
		got, err := newOnA.Finish(ctx, offer.JobID, offer.DispatchID, result)
		if err != nil || got.State != centerstore.Finished || got.Result != result {
			t.Fatalf("late result = %+v, %v", got, err)
		}
	}
	if _, err := newOnA.Finish(ctx, offer.JobID, offer.DispatchID, centerstore.Result{ExitCode: 9}); !errors.Is(err, centerstore.ErrConflict) {
		t.Fatalf("changed duplicate result = %v", err)
	}
	reconcile(t, newOnA, false)
}

func TestRevokeAfterEnqueueBlocksWriteAndReply(t *testing.T) {
	s := testStore(t)
	a := Scheduler{CenterID: "center-a", Store: s}
	c := attach(t, a, "executor-a")
	submit(t, a, "job-one")
	reconcile(t, c, true)
	job, err := s.Job(t.Context(), "job-one")
	if err != nil || job.DispatchID == "" {
		t.Fatalf("claimed job = %+v, %v", job, err)
	}
	if _, err := s.RevokeExecutor(t.Context(), "admin", "executor-a"); err != nil {
		t.Fatal(err)
	}
	if err := c.WriteNext(t.Context(), func(Offer) error { t.Error("wrote after revoke"); return nil }); !errors.Is(err, centerstore.ErrFenced) {
		t.Fatalf("write after revoke = %v", err)
	}
	if _, err := c.Acknowledge(t.Context(), "job-one", job.DispatchID); !errors.Is(err, centerstore.ErrFenced) {
		t.Fatalf("ack after revoke = %v", err)
	}
	if _, err := a.Attach(t.Context(), "executor-a", 1); !errors.Is(err, centerstore.ErrFenced) {
		t.Fatalf("attach after revoke = %v", err)
	}
	if job, err := s.Job(t.Context(), "job-one"); err != nil || job.State != centerstore.ResultUnknown {
		t.Fatalf("revoked job = %+v, %v", job, err)
	}
}

func TestWriteFailureDoesNotReturnToPending(t *testing.T) {
	s := testStore(t)
	a := Scheduler{CenterID: "center-a", Store: s}
	c := attach(t, a, "executor-a")
	submit(t, a, "job-one")
	reconcile(t, c, true)
	failure := errors.New("write outcome unknown")
	if err := c.WriteNext(t.Context(), func(Offer) error { return failure }); !errors.Is(err, failure) {
		t.Fatalf("write failure = %v", err)
	}
	if job, err := s.Job(t.Context(), "job-one"); err != nil || job.State != centerstore.ResultUnknown {
		t.Fatalf("ambiguous job = %+v, %v", job, err)
	}
	submit(t, a, "job-one") // Exact submission retry does not reset state.
	reconcile(t, c, false)
	if _, err := a.Submit(t.Context(), centerstore.JobSpec{ID: "job-one", ExecutorID: "executor-a", ContentRef: "different"}); !errors.Is(err, centerstore.ErrConflict) {
		t.Fatalf("conflicting submission = %v", err)
	}
}

func TestNotifyDoesNotBlockOrRequireDurability(t *testing.T) {
	n := new(LocalNotify)
	ch, cancel := n.Subscribe()
	n.Hint(Hint{ExecutorID: "a"})
	n.Hint(Hint{ExecutorID: "b"}) // Subscriber is full; later hint is dropped.
	if hint := <-ch; hint.ExecutorID != "a" {
		t.Fatalf("hint = %+v", hint)
	}
	cancel()
	cancel()
	if _, ok := <-ch; ok {
		t.Fatal("expected a closed subscription")
	}
}

func testStore(t *testing.T) *centerstore.JSON {
	t.Helper()
	s, err := centerstore.OpenJSON(filepath.Join(t.TempDir(), "state.json"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"executor-a", "executor-b"} {
		if _, err := s.RegisterExecutor(t.Context(), "admin", id, id); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func submit(t *testing.T, s Scheduler, id string) {
	t.Helper()
	if _, err := s.Submit(t.Context(), centerstore.JobSpec{ID: id, ExecutorID: "executor-a", ContentRef: "opaque-" + id}); err != nil {
		t.Fatal(err)
	}
}

func attach(t *testing.T, s Scheduler, id string) *Connection {
	t.Helper()
	c, err := s.Attach(t.Context(), id, 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func reconcile(t *testing.T, c *Connection, want bool) {
	t.Helper()
	if got, err := c.ReconcileOne(t.Context()); err != nil || got != want {
		t.Fatalf("reconcile = %v, %v; want %v", got, err, want)
	}
}

func take(t *testing.T, c *Connection) Offer {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var offer Offer
	if err := c.WriteNext(ctx, func(m Offer) error { offer = m; return nil }); err != nil {
		t.Fatal(err)
	}
	return offer
}

func TestRevokedUserGrantCannotWriteQueuedOffer(t *testing.T) {
	ctx := t.Context()
	store := testStore(t)
	request := centerpolicy.Request{User: centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-1"}, WorkspaceID: "test", AgentID: "agent-a", ExecutorID: "executor-a", Operation: "diagnose"}
	grant := centerstore.Grant{Request: request, UserAllows: true, AgentAllows: true, ExecutorAllows: true}
	policy, err := store.ReplacePolicy(ctx, 0, []centerstore.Grant{grant})
	if err != nil {
		t.Fatal(err)
	}
	s := Scheduler{CenterID: "center-a", Store: store, Authority: store}
	connection := attach(t, s, "executor-a")
	job := centerstore.JobSpec{ID: "job-policy", ExecutorID: "executor-a", ContentRef: "opaque", Authorization: request}
	if _, err := s.Submit(ctx, job); err != nil {
		t.Fatal(err)
	}
	reconcile(t, connection, true)
	grant.UserAllows = false
	if _, err := store.ReplacePolicy(ctx, policy, []centerstore.Grant{grant}); err != nil {
		t.Fatal(err)
	}
	grant.UserAllows = true
	if _, err := store.ReplacePolicy(ctx, policy, []centerstore.Grant{grant}); !errors.Is(err, centerstore.ErrConflict) {
		t.Fatalf("stale policy write = %v", err)
	}
	if err := connection.WriteNext(ctx, func(Offer) error { t.Error("wrote after user revoke"); return nil }); !errors.Is(err, centerpolicy.ErrDenied) {
		t.Fatalf("write error = %v", err)
	}
	job.ID = "job-next-policy"
	if _, err := s.Submit(ctx, job); !errors.Is(err, centerpolicy.ErrDenied) {
		t.Fatalf("submit after user revoke = %v", err)
	}
	reconcile(t, connection, false)
}
