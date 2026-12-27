package storetest

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/event"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// Open starts with empty state. Calling the returned function replaces the
// current connection with one backed by the same durable data.
type Open func(*testing.T, event.Publisher) func() ContractStore

type ContractStore interface {
	storeprotocol.Chat
	centerprotocol.AgentEventSource
	storeprotocol.Registry
	storeprotocol.ReadyExecutors
	storeprotocol.Dispatch
	storeprotocol.SealedJobSubmitter
	AccessStore
	CancelAgentJob(context.Context, storeprotocol.JobScope, string) (storeprotocol.Job, error)
}

func CheckChat(t *testing.T, open Open) {
	ctx := t.Context()
	bus := event.NewBus()
	hints := bus.Subscribe(ctx)
	reopen := open(t, bus)
	j := reopen()
	owner := centerpolicy.Subject{Issuer: "https://fixture.test", ID: "owner"}
	ref := storeprotocol.ChatRef{WorkspaceID: "ws", AgentID: "agent"}
	if _, err := j.CreateWorkspace(ctx, owner, ref.WorkspaceID); err != nil {
		t.Fatal(err)
	}
	if _, err := j.CreateAgent(ctx, owner, ref.WorkspaceID, ref.AgentID, "assistant"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"first", "second"} {
		if _, err := j.AppendMessage(ctx, owner, storeprotocol.ChatMessage{
			WorkspaceID: ref.WorkspaceID, AgentID: ref.AgentID, ID: id, Kind: storeprotocol.ChatAssistant, Images: &centerprotocol.ImageRef{Direction: centerprotocol.ChatAssistant, Format: centerprotocol.SealedMessageFormat, Version: "0123456789abcdef0123456789abcdef", Digest: centerprotocol.ImageDigest([]byte(id)), Wrapped: "dGVzdA=="},
		}); err != nil {
			t.Fatal(err)
		}
	}
	expectHints(t, hints, func(e event.Event) bool {
		return e.WorkspaceID == ref.WorkspaceID && e.AgentID == ref.AgentID
	}, event.ChatMessageCreated)
	// Persisted transcript cursors remain valid.
	j = reopen()
	after := 1
	q := centerprotocol.AgentEventsRequest{Owner: owner, Ref: ref, After: &after}
	events, err := j.ReadAgentEvents(ctx, q)
	if err != nil || events.Page == nil || events.Page.Next != 2 || len(events.Page.Messages) != 1 || events.Page.Messages[0].ID != "second" ||
		events.Tools == nil || len(*events.Tools) != 0 {
		t.Fatalf("resume = %+v, %v", events, err)
	}
	after = 3
	if _, err := j.ReadAgentEvents(ctx, q); !errors.Is(err, centerprotocol.ErrAgentEventsCursor) {
		t.Fatalf("future cursor = %v", err)
	}

	after = -1
	if _, err := j.ReadAgentEvents(ctx, q); !errors.Is(err, centerprotocol.ErrAgentEventsInvalid) {
		t.Fatalf("invalid request = %v", err)
	}
	after = 2
	foreign := q
	foreign.Owner.ID = "other"
	if _, err := j.ReadAgentEvents(ctx, foreign); !errors.Is(err, centerprotocol.ErrAgentEventsNotFound) {
		t.Fatalf("owner mismatch = %v", err)
	}

	q.ToolsVersion = events.ToolsVersion
	unchanged, err := j.ReadAgentEvents(ctx, q)
	if err != nil || unchanged.Page != nil || unchanged.Tools != nil {
		t.Fatalf("unchanged: %+v %v", unchanged, err)
	}
}

func CheckDispatch(t *testing.T, open Open) {
	ctx := t.Context()
	bus := event.NewBus()
	hints := bus.Subscribe(ctx)
	reopen := open(t, bus)
	s := reopen()
	if _, err := s.RegisterExecutor(ctx, "admin", "node", "node"); err != nil {
		t.Fatal(err)
	}
	auth := centerpolicy.Request{
		User:        centerpolicy.Subject{Issuer: "https://fixture.test", ID: "owner"},
		WorkspaceID: "ws", AgentID: "agent", ExecutorID: "node", Operation: "shell",
	}
	rev := Authorize(t, s, auth)
	signed := []byte(`{"fixture":true}`)
	content := centersecret.Envelope{Nonce: []byte("nonce"), Ciphertext: []byte("sealed"), WrappedKey: []byte("key")}
	for _, id := range []string{"old", "cancelled"} {
		if _, err := s.SubmitSealedJob(ctx, storeprotocol.SealedJobSubmission{
			Spec:     storeprotocol.JobSpec{ID: id, ExecutorID: "node", ContentRef: id + "-content", Authorization: auth},
			Envelope: signed, Content: content,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// Observe publication at the Store boundary, independently of stream delivery.
	expectHints(t, hints, func(e event.Event) bool {
		return e.JobID == "old" && e.ExecutorID == "node"
	}, event.JobAvailable, event.JobStateChanged)
	scope := storeprotocol.JobScope{User: auth.User, WorkspaceID: auth.WorkspaceID, AgentID: auth.AgentID, ExecutorID: auth.ExecutorID}
	if _, err := s.CancelAgentJob(ctx, scope, "cancelled"); err != nil {
		t.Fatal(err)
	}
	session, err := s.Attach(ctx, "node", "center")
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.ListReadyExecutors(ctx, storeprotocol.ReadyExecutorsRequest{CenterID: "center"})
	if err != nil || len(page.IDs) != 1 || page.IDs[0] != "node" {
		t.Fatalf("ready executors %+v, %v", page, err)
	}
	q := storeprotocol.DispatchRequest{Session: session, DispatchID: "dispatch"}
	if _, err := s.ChangePolicyDelegation(ctx, storeprotocol.PolicyDelegationChange{Action: storeprotocol.PolicyDelete, Expected: rev, Delegation: storeprotocol.ExecutorDelegation{User: auth.User, ExecutorID: "node", Operation: "shell"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PrepareDispatch(ctx, q); !errors.Is(err, storeprotocol.ErrNotFound) {
		t.Fatalf("prepared a cancelled or unauthorized job: %v", err)
	}
	Authorize(t, s, auth)
	if old, err := s.Job(ctx, "old"); err != nil || old.State != storeprotocol.Cancelled {
		t.Fatalf("old grant jobs: %+v %v", old, err)
	}
	if _, err := s.SubmitSealedJob(ctx, storeprotocol.SealedJobSubmission{Spec: storeprotocol.JobSpec{ID: "job", ExecutorID: "node", ContentRef: "job-content", Authorization: auth}, Envelope: signed, Content: content}); err != nil {
		t.Fatal(err)
	}
	prepared, err := s.PrepareDispatch(ctx, q)
	if err != nil || prepared.Job.Spec.ID != "job" || prepared.Job.State != storeprotocol.Claimed ||
		prepared.Job.DispatchID != q.DispatchID || !prepared.Job.StartBy.After(time.Now()) || string(prepared.Signed) != string(signed) {
		t.Fatalf("prepare: %+v, %v", prepared, err)
	}
	env, err := storeprotocol.DecodeSealed(prepared.Sealed)
	if err != nil || !env.Equal(content) {
		t.Fatalf("sealed input: %+v, %v", env, err)
	}
	s = reopen()
	job, err := s.Job(ctx, "job")
	if err != nil || !job.StartBy.Equal(prepared.Job.StartBy) {
		t.Fatalf("persisted startup deadline: %+v, %v", job, err)
	}
	if _, err := s.PrepareDispatch(ctx, q); !errors.Is(err, storeprotocol.ErrNotFound) {
		t.Fatalf("reissued the same job: %v", err)
	}

	next, err := s.Attach(ctx, "node", "second")
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.PrepareDispatch(ctx, q); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("stale session: %v", err)
	}
	job, err = s.Job(ctx, "job")
	if err != nil || job.State != storeprotocol.ResultUnknown {
		t.Fatalf("lost unresolved claim: %+v %v", job, err)
	}
	for range 2 {
		job, err = s.Finish(ctx, next, "job", q.DispatchID, storeprotocol.Result{ExitCode: 7})
		if err != nil || job.State != storeprotocol.Finished || job.Result.ExitCode != 7 {
			t.Fatalf("late result: %+v %v", job, err)
		}
	}
}

// The fixture uses a dedicated, unsaturated publisher. Neither ordering nor
// timing relative to the RPC response is part of the contract.
func expectHints(t *testing.T, hints <-chan event.Event, match func(event.Event) bool, kinds ...event.Type) {
	t.Helper()
	missing := make(map[event.Type]bool)
	for _, kind := range kinds {
		missing[kind] = true
	}
	deadline := time.After(2 * time.Second)
	for len(missing) > 0 {
		select {
		case hint, ok := <-hints:
			if !ok {
				t.Fatal("event source closed")
			}
			if match(hint) {
				delete(missing, hint.Type)
			}
		case <-deadline:
			t.Fatal("missing committed hints", missing)
		}
	}
}
