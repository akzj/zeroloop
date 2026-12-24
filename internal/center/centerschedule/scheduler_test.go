package centerschedule

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/store/storetest"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestTwoCentersReconcileLostHintAndFenceOldConnection(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	auth := storetest.Grant(t, s, "executor-a")
	a := Scheduler{CenterID: "center-a", Store: s}
	b := Scheduler{CenterID: "center-b", Store: s}
	aOld := attach(t, a, "executor-a")

	// Nobody was subscribed when the only notification was sent.
	first := storetest.Submission(storeprotocol.JobSpec{ID: "job-first", ExecutorID: "executor-a", ContentRef: "opaque-job-first", Authorization: auth})
	if _, err := s.SubmitSealedJob(ctx, first); err != nil {
		t.Fatal(err)
	}
	take(t, aOld)
	bCurrent := attach(t, b, "executor-a")
	if err := aOld.SendNext(ctx, time.Millisecond, nil, func(centerprotocol.ExecutorFrame) error {
		t.Error("stale connection wrote offer")
		return nil
	}); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("stale send: %v", err)
	}
	if got, err := s.Job(ctx, "job-first"); err != nil || got.State != storeprotocol.ResultUnknown {
		t.Fatalf("old claim = %+v, %v", got, err)
	}
	none(t, bCurrent)
	second := storetest.Submission(storeprotocol.JobSpec{ID: "job-next", ExecutorID: "executor-a", ContentRef: "opaque-job-next", Authorization: auth})
	if _, err := s.SubmitSealedJob(ctx, second); err != nil {
		t.Fatal(err)
	}
	offer := take(t, bCurrent)
	if offer.JobID != "job-next" || offer.ContentRef != "opaque-job-next" {
		t.Fatalf("unexpected offer: %+v", offer)
	}
	if state, err := bCurrent.Acknowledge(ctx, offer.JobID, offer.DispatchID); err != nil || state.State != storeprotocol.Accepted {
		t.Fatalf("ack = %+v, %v", state, err)
	}
	newOnA := attach(t, a, "executor-a")
	if _, err := bCurrent.Finish(ctx, offer.JobID, offer.DispatchID, storeprotocol.Result{}); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("old connection still completed result: %v", err)
	}
	other := attach(t, b, "executor-b")
	if _, err := other.Finish(ctx, offer.JobID, offer.DispatchID, storeprotocol.Result{}); !errors.Is(err, storeprotocol.ErrNotFound) {
		t.Fatalf("other executor completed result: %v", err)
	}
	if _, err := newOnA.Finish(ctx, offer.JobID, "wrong-dispatch", storeprotocol.Result{}); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("wrong dispatch completed result: %v", err)
	}
	result := storeprotocol.Result{ExitCode: 7, LogsRef: "encrypted-output"}
	for range 2 {
		got, err := newOnA.Finish(ctx, offer.JobID, offer.DispatchID, result)
		if err != nil || got.State != storeprotocol.Finished || got.Result != result {
			t.Fatalf("late result = %+v, %v", got, err)
		}
	}
	if _, err := newOnA.Finish(ctx, offer.JobID, offer.DispatchID, storeprotocol.Result{ExitCode: 9}); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("changed duplicate result = %v", err)
	}
	none(t, newOnA)
}

func TestRevokeBlocksFurtherDispatchAndReply(t *testing.T) {
	s := testStore(t)
	a := Scheduler{CenterID: "center-a", Store: s}
	c := attach(t, a, "executor-a")
	submit(t, s, "job-one")
	take(t, c)
	job, err := s.Job(t.Context(), "job-one")
	if err != nil || job.DispatchID == "" {
		t.Fatalf("claimed job = %+v, %v", job, err)
	}
	if _, err := s.RevokeExecutor(t.Context(), "admin", "executor-a"); err != nil {
		t.Fatal(err)
	}
	if err := c.SendNext(t.Context(), time.Millisecond, nil, func(centerprotocol.ExecutorFrame) error { t.Error("wrote after revoke"); return nil }); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("write after revoke = %v", err)
	}
	if _, err := c.Acknowledge(t.Context(), "job-one", job.DispatchID); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("ack after revoke = %v", err)
	}
	if _, err := a.Attach(t.Context(), "executor-a"); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("attach after revoke = %v", err)
	}
	if job, err := s.Job(t.Context(), "job-one"); err != nil || job.State != storeprotocol.ResultUnknown {
		t.Fatalf("revoked job = %+v, %v", job, err)
	}
}

func TestWriteFailureDoesNotReturnToPending(t *testing.T) {
	s := testStore(t)
	a := Scheduler{CenterID: "center-a", Store: s}
	c := attach(t, a, "executor-a")
	q := submit(t, s, "job-one")
	failure := errors.New("write outcome unknown")
	if err := c.SendNext(t.Context(), time.Millisecond, nil, func(centerprotocol.ExecutorFrame) error { return failure }); !errors.Is(err, failure) {
		t.Fatalf("write failure = %v", err)
	}
	if job, err := s.Job(t.Context(), "job-one"); err != nil || job.State != storeprotocol.ResultUnknown {
		t.Fatalf("ambiguous job = %+v, %v", job, err)
	}
	if _, err := s.SubmitSealedJob(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	none(t, c)
	q.Spec.ContentRef = "different"
	if _, err := s.SubmitSealedJob(t.Context(), q); !errors.Is(err, storeprotocol.ErrConflict) {
		t.Fatalf("conflicting submission = %v", err)
	}
}

func testStore(t *testing.T) *storeimpl.JSON {
	t.Helper()
	s, err := storeimpl.OpenJSON(filepath.Join(t.TempDir(), "state.json"))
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

func submit(t *testing.T, s *storeimpl.JSON, id string) storeprotocol.SealedJobSubmission {
	t.Helper()
	auth := storetest.Grant(t, s, "executor-a")
	q := storetest.Submission(storeprotocol.JobSpec{ID: id, ExecutorID: "executor-a", ContentRef: "opaque-" + id, Authorization: auth})
	if _, err := s.SubmitSealedJob(t.Context(), q); err != nil {
		t.Fatal(err)
	}
	return q
}

func attach(t *testing.T, s Scheduler, id string) *Connection {
	t.Helper()
	c, err := s.Attach(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c
}

func take(t *testing.T, c *Connection) centerprotocol.ExecutorFrame {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var offer centerprotocol.ExecutorFrame
	if err := c.SendNext(ctx, time.Millisecond, nil, func(frame centerprotocol.ExecutorFrame) error { offer = frame; return nil }); err != nil {
		t.Fatal(err)
	}
	return offer
}

func none(t *testing.T, c *Connection) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Millisecond)
	defer cancel()
	if err := c.SendNext(ctx, time.Millisecond, nil, func(centerprotocol.ExecutorFrame) error {
		t.Error("unexpected repeated offer")
		return nil
	}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected no pending work: %v", err)
	}
}

type drainDuringClaimStore struct {
	*storeimpl.JSON
	requestDrain func()
}

func (s drainDuringClaimStore) PrepareDispatch(ctx context.Context, q storeprotocol.DispatchRequest) (storeprotocol.PreparedDispatch, error) {
	prepared, err := s.JSON.PrepareDispatch(ctx, q)
	if err == nil {
		s.requestDrain()
	}
	return prepared, err
}

func TestDrainPreservesClaimAlreadyInFlight(t *testing.T) {
	ctx := t.Context()
	s := testStore(t)
	auth := storetest.Grant(t, s, "executor-a")
	for _, id := range []string{"job-first", "job-next"} {
		if _, err := s.SubmitSealedJob(ctx, storetest.Submission(storeprotocol.JobSpec{
			ID: id, ExecutorID: "executor-a", ContentRef: "opaque-" + id, Authorization: auth,
		})); err != nil {
			t.Fatal(err)
		}
	}
	drain := make(chan struct{})
	scheduler := Scheduler{CenterID: "center-a", Store: drainDuringClaimStore{s, func() { close(drain) }}}
	connection := attach(t, scheduler, "executor-a")
	var offer centerprotocol.ExecutorFrame
	if err := connection.SendNextUntilDrain(ctx, time.Millisecond, nil, drain, func(frame centerprotocol.ExecutorFrame) error {
		offer = frame
		return nil
	}); err != nil || offer.JobID != "job-first" {
		t.Fatalf("in-flight offer: %v, %v", offer.JobID, err)
	}
	if job, err := connection.Finish(ctx, offer.JobID, offer.DispatchID, storeprotocol.Result{}); err != nil || job.State != storeprotocol.Finished {
		t.Fatalf("in-flight result: %v, %v", job.State, err)
	}
	if err := connection.SendNextUntilDrain(ctx, time.Millisecond, nil, drain, func(centerprotocol.ExecutorFrame) error {
		t.Error("draining session sent another offer")
		return nil
	}); !errors.Is(err, ErrDraining) {
		t.Fatalf("drain result: %v", err)
	}
	replacement := attach(t, Scheduler{CenterID: "center-a", Store: s}, "executor-a")
	if next := take(t, replacement); next.JobID != "job-next" {
		t.Fatalf("replacement received %v", next.JobID)
	}
}
