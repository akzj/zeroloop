package centerstore

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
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
	if _, err := store.ReplacePolicy(ctx, 0, []Grant{{Request: auth, UserAllows: true, AgentAllows: true, ExecutorAllows: true}}); err != nil {
		t.Fatal(err)
	}
	scope := JobScope{User: user, WorkspaceID: "ws", AgentID: "agent", ExecutorID: "node"}
	other := scope
	other.AgentID = "peer"
	content := centersecret.Envelope{Nonce: []byte("nonce"), Ciphertext: []byte("sealed"), WrappedKey: []byte("key")}
	q := SealedJobSubmission{Spec: JobSpec{ID: "job", ExecutorID: "node", ContentRef: "content", Authorization: auth}, Envelope: []byte(`{"fixture":true}`), Content: content}
	for range 2 {
		if job, err := store.SubmitSealedJob(ctx, q); err != nil || job.State != Pending {
			t.Fatalf("submit: %+v, %v", job, err)
		}
	}
	nodes, err := store.ExecutorsForAgent(ctx, scope)
	if err != nil || len(nodes) != 1 || nodes[0].Operations[0] != "shell" {
		t.Fatalf("executor visibility: %+v %v", nodes, err)
	}
	if foreign, err := store.JobsForAgent(ctx, other); err != nil || len(foreign) != 0 {
		t.Fatalf("cross-Agent listing: %+v %v", foreign, err)
	}
	session, err := store.Attach(ctx, "node", "center")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Claim(ctx, session, "job", "dispatch"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Acknowledge(ctx, session, "job", "dispatch"); err != nil {
		t.Fatal(err)
	}
	update := JobOutputUpdate{ExecutorID: "node", JobID: "job", DispatchID: "dispatch", Size: 6, Envelope: content}
	if _, err := store.PublishJobOutput(ctx, update); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadAgentJob(ctx, JobReadRequest{Scope: other, ID: "job"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Agent read: %v", err)
	}
	if _, err := store.CancelAgentJob(ctx, other, "job"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-Agent cancel: %v", err)
	}
	job, err := store.CancelAgentJob(ctx, scope, "job")
	if err != nil || !job.CancelRequested || job.State != Accepted {
		t.Fatalf("active cancel: %+v %v", job, err)
	}
	q.Spec.ID, q.Spec.ContentRef = "pending", "pending-content"
	if _, err := store.SubmitSealedJob(ctx, q); err != nil {
		t.Fatal(err)
	}
	job, err = store.CancelAgentJob(ctx, scope, "pending")
	if err != nil || job.State != Cancelled {
		t.Fatalf("pending cancel: %+v %v", job, err)
	}
	reopened, err := OpenJSON(path)
	if err != nil {
		t.Fatal(err)
	}
	read, err := reopened.ReadAgentJob(ctx, JobReadRequest{Scope: scope, ID: "job"})
	if err != nil || !read.Job.CancelRequested || read.Job.OutputBytes != 6 || read.Output == nil || !sealedEqual(*read.Output, content) {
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
	ref := ChatRef{WorkspaceID: "ws", AgentID: "b"}
	msg := ChatMessage{ID: "first", WorkspaceID: "ws", AgentID: "b", Kind: ChatUser, Text: "hello", FromAgent: "a", PeerDepth: 1}
	for range 2 {
		if _, err := store.AppendMessage(ctx, user, msg); err != nil {
			t.Fatal(err)
		}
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
		got, err := store.NextChatMessage(ctx, "a")
		if err != nil || got.ID != "first" {
			t.Fatalf("replayed first: %+v %v", got, err)
		}
	}
	if _, err := store.ResolveAgentScope(ctx, ChatOrigin{ChatRef: ref, WorkerID: "b", EventID: "first"}); !errors.Is(err, ErrFenced) {
		t.Fatalf("wrong worker scope: %v", err)
	}
	scope, err := store.ResolveAgentScope(ctx, ChatOrigin{ChatRef: ref, WorkerID: "a", EventID: "first"})
	if err != nil || scope.User != user || scope.PeerDepth != 1 {
		t.Fatalf("scope: %+v %v", scope, err)
	}
	receipt := ChatReceipt{ChatRef: ref, WorkerID: "a", MessageID: "first"}
	for range 2 {
		if _, err := store.AcknowledgeChatMessage(ctx, receipt); err != nil {
			t.Fatal(err)
		}
	}
	got, err := store.NextChatMessage(ctx, "a")
	if err != nil || got.ID != "second" {
		t.Fatalf("second: %+v %v", got, err)
	}
}
