package store

import (
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/store/storetest"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestAgentJobToolsKeepScopeAndPersistState(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "store.json")
	store, err := OpenJSON(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RegisterExecutor(ctx, "admin", "node", "node"); err != nil {
		t.Fatal(err)
	}
	user := centerpolicy.Subject{Issuer: "https://fixture.test", ID: "owner"}
	auth := centerpolicy.Request{User: user, WorkspaceID: "ws", AgentID: "agent", ExecutorID: "node", Operation: "shell"}
	if _, err := store.ChangePolicyGrant(ctx, storeprotocol.PolicyGrantChange{Action: storeprotocol.PolicyCreate, Grant: storeprotocol.Grant{Request: auth, UserAllows: true, AgentAllows: true, ExecutorAllows: true}}); err != nil {
		t.Fatal(err)
	}
	scope := storeprotocol.JobScope{User: user, WorkspaceID: "ws", AgentID: "agent", ExecutorID: "node"}
	other := scope
	other.AgentID = "peer"
	content := centersecret.Envelope{Nonce: []byte("nonce"), Ciphertext: []byte("sealed"), WrappedKey: []byte("key")}
	q := storeprotocol.SealedJobSubmission{Spec: storeprotocol.JobSpec{ID: "job", ExecutorID: "node", ContentRef: "content", Authorization: auth}, Envelope: []byte(`{"fixture":true}`), Content: content}
	for range 2 {
		if job, err := store.SubmitSealedJob(ctx, q); err != nil || job.State != storeprotocol.Pending {
			t.Fatalf("submit: %+v, %v", job, err)
		}
	}
	nodes, err := store.ExecutorsForAgent(ctx, scope)
	if err != nil || len(nodes) != 1 || nodes[0].Operations[0] != "shell" {
		t.Fatalf("executor visibility: %+v %v", nodes, err)
	}
	if foreign, err := store.JobsForAgent(ctx, storeprotocol.AgentJobsRequest{Scope: other}); err != nil || len(foreign.Jobs) != 0 {
		t.Fatalf("cross-Agent listing: %+v %v", foreign, err)
	}
	session, err := store.Attach(ctx, "node", "center")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.PrepareDispatch(ctx, storeprotocol.DispatchRequest{Session: session, DispatchID: "dispatch"}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Acknowledge(ctx, session, "job", "dispatch"); err != nil {
		t.Fatal(err)
	}
	update := storeprotocol.JobOutputUpdate{ExecutorID: "node", JobID: "job", DispatchID: "dispatch", Size: 6, Envelope: content}
	if _, err := store.PublishJobOutput(ctx, update); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadAgentJob(ctx, storeprotocol.JobReadRequest{Scope: other, ID: "job"}); !errors.Is(err, storeprotocol.ErrNotFound) {
		t.Fatalf("cross-Agent read: %v", err)
	}
	if _, err := store.CancelAgentJob(ctx, other, "job"); !errors.Is(err, storeprotocol.ErrNotFound) {
		t.Fatalf("cross-Agent cancel: %v", err)
	}
	job, err := store.CancelAgentJob(ctx, scope, "job")
	if err != nil || !job.CancelRequested || job.State != storeprotocol.Accepted {
		t.Fatalf("active cancel: %+v %v", job, err)
	}
	q.Spec.ID, q.Spec.ContentRef = "pending", "pending-content"
	if _, err := store.SubmitSealedJob(ctx, q); err != nil {
		t.Fatal(err)
	}
	job, err = store.CancelAgentJob(ctx, scope, "pending")
	if err != nil || job.State != storeprotocol.Cancelled {
		t.Fatalf("pending cancel: %+v %v", job, err)
	}
	reopened, err := OpenJSON(path)
	if err != nil {
		t.Fatal(err)
	}
	read, err := reopened.ReadAgentJob(ctx, storeprotocol.JobReadRequest{Scope: scope, ID: "job"})
	if err != nil || !read.Job.CancelRequested || read.Job.OutputBytes != 6 || read.Output == nil || !read.Output.Equal(content) {
		t.Fatalf("durable result: %+v %v", read, err)
	}
}

func TestChatDeliveryIsDurableOrderedAndBoundToWorker(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "store.json")
	store, err := OpenJSON(path)
	if err != nil {
		t.Fatal(err)
	}
	user := centerpolicy.Subject{Issuer: "https://fixture.test", ID: "owner"}
	if _, err := store.CreateWorkspace(ctx, user, "ws"); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		if _, err := store.CreateAgent(ctx, user, "ws", id, id); err != nil {
			t.Fatal(err)
		}
		if _, err := store.RegisterWorker(ctx, id, [32]byte{1}); err != nil {
			t.Fatal(err)
		}
	}
	ref := storeprotocol.ChatRef{WorkspaceID: "ws", AgentID: "b"}
	msg := storeprotocol.ChatMessage{ID: "first", WorkspaceID: "ws", AgentID: "b", Kind: storeprotocol.ChatUser, Text: "hello", FromAgent: "a", PeerDepth: 1}
	for range 2 {
		if _, err := store.AppendMessage(ctx, user, msg); err != nil {
			t.Fatal(err)
		}
	}
	other := storeprotocol.ChatMessage{ID: "between", WorkspaceID: "ws", AgentID: "a", Kind: storeprotocol.ChatUser, Images: testChatRef(storeprotocol.ChatUser)}
	if _, err := store.AppendMessage(ctx, user, other); err != nil {
		t.Fatal(err)
	}
	msg.ID = "second"
	if _, err := store.AppendMessage(ctx, user, msg); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		store, err = OpenJSON(path)
		if err != nil {
			t.Fatal(err)
		}
		got, err := store.NextInbox(ctx, storeprotocol.InboxRequest{WorkerID: "a"})
		if err != nil || len(got) != 3 {
			t.Fatalf("replayed batch: %+v %v", got, err)
		}
		for i, want := range []struct {
			id    string
			agent uint64
		}{{"chat:first", 1}, {"chat:between", 1}, {"chat:second", 2}} {
			if got[i].WorkspaceSeq != uint64(i+1) || got[i].AgentSeq != want.agent || got[i].Event.ID != want.id {
				t.Fatalf("delivery %d: %+v", i, got[i])
			}
		}
	}
	if _, err := store.ResolveAgentScope(ctx, storeprotocol.ChatOrigin{ChatRef: ref, WorkerID: "b", EventID: "first"}); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("wrong worker scope: %v", err)
	}
	scope, err := store.ResolveAgentScope(ctx, storeprotocol.ChatOrigin{ChatRef: ref, WorkerID: "a", EventID: "first"})
	if err != nil || scope.User != user || scope.PeerDepth != 1 {
		t.Fatalf("scope: %+v %v", scope, err)
	}
	if _, err := store.NextInbox(ctx, storeprotocol.InboxRequest{WorkerID: "b"}); !errors.Is(err, storeprotocol.ErrNotFound) {
		t.Fatalf("different worker got bound Workspace: %v", err)
	}
	receipt := storeprotocol.InboxReceipt{WorkspaceID: "ws", WorkerID: "a", Through: 2}
	if _, err := store.AcknowledgeInbox(ctx, storeprotocol.InboxReceipt{WorkspaceID: "ws", WorkerID: "b", Through: 2}); !errors.Is(err, storeprotocol.ErrFenced) {
		t.Fatalf("different worker acknowledged batch: %v", err)
	}
	for range 2 {
		if _, err := store.AcknowledgeInbox(ctx, receipt); err != nil {
			t.Fatal(err)
		}
	}
	store, err = OpenJSON(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := store.NextInbox(ctx, storeprotocol.InboxRequest{WorkerID: "a"})
	if err != nil || len(got) != 1 || got[0].Event.ID != "chat:second" || got[0].WorkspaceSeq != 3 || got[0].AgentSeq != 2 {
		t.Fatalf("remaining event: %+v %v", got, err)
	}
	messages, err := store.ListMessages(ctx, user, "ws", "b", 10)
	if err != nil || len(messages) != 2 || messages[0].Delivery != "delivered" || messages[1].Delivery != "pending" {
		t.Fatalf("transcript statuses: %+v %v", messages, err)
	}
}

func TestJobsPagesKeepUserAndAgentScope(t *testing.T) {
	ctx := t.Context()
	s := openTestJSON(t, filepath.Join(t.TempDir(), "store.json"))
	if _, err := s.RegisterExecutor(ctx, "operator", "node", "node"); err != nil {
		t.Fatal(err)
	}
	owner := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "owner"}
	auth := centerpolicy.Request{User: owner, WorkspaceID: "ws", AgentID: "agent", ExecutorID: "node", Operation: "shell"}
	for _, subject := range []centerpolicy.Subject{owner, {Issuer: owner.Issuer, ID: "other"}} {
		r := auth
		r.User = subject
		if _, err := s.ChangePolicyGrant(ctx, storeprotocol.PolicyGrantChange{Action: storeprotocol.PolicyCreate, Grant: storeprotocol.Grant{Request: r, UserAllows: true, AgentAllows: true, ExecutorAllows: true}}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 52 {
		request := auth
		if i == 0 {
			request.User.ID = "other"
		}
		if _, err := s.SubmitSealedJob(ctx, storetest.Submission(storeprotocol.JobSpec{ID: fmt.Sprintf("job-%02d", i), ExecutorID: "node", ContentRef: fmt.Sprintf("fixture-%02d", i), Authorization: request})); err != nil {
			t.Fatal(err)
		}
	}
	q := storeprotocol.JobsForUserRequest{User: owner, WorkspaceID: "ws"}
	first, err := s.ListJobsForUser(ctx, q)
	if err != nil || len(first.Jobs) != 50 || first.Jobs[0].Spec.ID != "job-01" || first.Next != "job-50" {
		t.Fatalf("first page count=%d next=%q: %v", len(first.Jobs), first.Next, err)
	}
	agent := storeprotocol.JobScope{User: owner, WorkspaceID: "ws", AgentID: "agent", ExecutorID: "node"}
	second, err := s.JobsForAgent(ctx, storeprotocol.AgentJobsRequest{Scope: agent, After: first.Next})
	if err != nil || second.Next != "" || len(second.Jobs) != 1 || second.Jobs[0].Spec.ID != "job-51" {
		t.Fatalf("second page: %+v, %v", second, err)
	}
}
