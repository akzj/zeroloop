package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/event"
	"github.com/akzj/zeroloop/internal/store/storetest"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestJobEventsCommitRetryAndBatch(t *testing.T) {
	ctx := t.Context()
	bus := event.NewBus()
	ch := bus.Subscribe(ctx)
	s, err := OpenJSONWithEvents(filepath.Join(t.TempDir(), "store.json"), bus)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(err)
	_, err = s.RegisterExecutor(ctx, "operator", "node", "node")
	must(err)
	session, err := s.Attach(ctx, "node", "a")
	must(err)
	auth := storetest.Grant(t, s, "node")
	expect := func(kind event.Type, id string) {
		t.Helper()
		select {
		case e := <-ch:
			if e.Type != kind || e.JobID != id || e.WorkspaceID != auth.WorkspaceID || e.AgentID != auth.AgentID || e.ExecutorID != "node" {
				t.Fatalf("unexpected event %+v", e)
			}
		default:
			t.Fatalf("missing %s for %s", kind, id)
		}
	}
	for _, id := range []string{"one", "two"} {
		q := storetest.Submission(storeprotocol.JobSpec{ID: id, ContentRef: id + "-content", ExecutorID: "node", Authorization: auth})
		_, err = s.SubmitSealedJob(ctx, q)
		must(err)
		expect(event.JobAvailable, id)
		expect(event.JobStateChanged, id)
		_, err = s.SubmitSealedJob(ctx, q)
		must(err)
		if len(ch) != 0 {
			t.Fatal("idempotent retry emitted events")
		}
		_, err = s.PrepareDispatch(ctx, storeprotocol.DispatchRequest{Session: session, DispatchID: "dispatch-" + id})
		must(err)
		expect(event.JobStateChanged, id)
	}
	scope := storeprotocol.JobScope{User: auth.User, WorkspaceID: auth.WorkspaceID, AgentID: auth.AgentID, ExecutorID: "node"}
	for range 2 {
		_, err = s.CancelAgentJob(ctx, scope, "one")
		must(err)
	}
	expect(event.JobStateChanged, "one")
	expect(event.JobCancelRequested, "one")
	if len(ch) != 0 {
		t.Fatal("duplicate cancellation event")
	}
	s.now = func() time.Time { return time.Now().Add(2 * resultTimeout) }
	n, err := s.Expire(ctx)
	must(err)
	if n != 2 || len(ch) != 2 {
		t.Fatalf("expired %d, events %d", n, len(ch))
	}
	seen := map[string]bool{}
	for range 2 {
		e := <-ch
		if e.Type != event.JobStateChanged {
			t.Fatal(e)
		}
		seen[e.JobID] = true
	}
	if !seen["one"] || !seen["two"] {
		t.Fatal(seen)
	}
	_, err = s.Expire(ctx)
	must(err)
	// A missing parent causes persistence to fail before rename.
	s.path = filepath.Join(t.TempDir(), "missing", "store.json")
	_, err = s.SubmitSealedJob(ctx, storetest.Submission(storeprotocol.JobSpec{ID: "three", ContentRef: "three-content", ExecutorID: "node", Authorization: auth}))
	if !errors.Is(err, storeprotocol.ErrUnavailable) || len(ch) != 0 {
		t.Fatalf("failed commit %v, events %d", err, len(ch))
	}
}

func TestReadyExecutorsScopePagination(t *testing.T) {
	s := openTestJSON(t, filepath.Join(t.TempDir(), "state.json"))
	s.state.Jobs = map[string]storeprotocol.Job{}
	s.state.Sessions = map[string]storeprotocol.Session{}
	for i := range 518 {
		id := fmt.Sprintf("node%04d", i)
		s.state.Executors[id] = storeprotocol.Executor{ID: id, State: storeprotocol.Active}
		center := "a"
		if i == 513 {
			center = "b"
		}
		s.state.Sessions[id] = storeprotocol.Session{ExecutorID: id, CenterID: center, Closed: i == 514, Epoch: 1}
		if i == 515 {
			s.state.Executors[id] = storeprotocol.Executor{ID: id, State: storeprotocol.Revoked}
		}
		state := storeprotocol.Pending
		if i == 516 {
			state = storeprotocol.Finished
		}
		for _, suffix := range []string{"a", "b"} {
			s.state.Jobs[id+suffix] = storeprotocol.Job{Spec: storeprotocol.JobSpec{ID: id + suffix, ExecutorID: id}, State: state, CancelRequested: i == 517}
		}
	}
	q := storeprotocol.ReadyExecutorsRequest{CenterID: "a"}
	first, err := s.ListReadyExecutors(t.Context(), q)
	if err != nil || len(first.IDs) != 512 || first.Next != "node0511" {
		t.Fatalf("page 1 %d %s %v", len(first.IDs), first.Next, err)
	}
	q.After = first.Next
	last, err := s.ListReadyExecutors(t.Context(), q)
	if err != nil || len(last.IDs) != 1 || last.IDs[0] != "node0512" || last.Next != "" {
		t.Fatalf("page 2 %+v %v", last, err)
	}
}
