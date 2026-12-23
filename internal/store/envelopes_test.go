package store

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestEnvelopePutGetAndListJobsForUser(t *testing.T) {
	ctx := t.Context()
	s, err := OpenJSON(filepath.Join(t.TempDir(), "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.RegisterExecutor(ctx, "operator", "node-a", "node-a"); err != nil {
		t.Fatal(err)
	}
	user := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-a"}
	other := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-b"}
	if _, err := s.Submit(ctx, storeprotocol.JobSpec{
		ID: "job-a", ExecutorID: "node-a", ContentRef: "uptime",
		Authorization: centerpolicy.Request{User: user, WorkspaceID: "ws1", AgentID: "agent", ExecutorID: "node-a", Operation: "task"},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Submit(ctx, storeprotocol.JobSpec{
		ID: "job-b", ExecutorID: "node-a", ContentRef: "uptime",
		Authorization: centerpolicy.Request{User: other, WorkspaceID: "ws1", AgentID: "agent", ExecutorID: "node-a", Operation: "task"},
	}); err != nil {
		t.Fatal(err)
	}

	raw := []byte(`{"job_id":"job-a","version":"v1"}`)
	if err := s.PutEnvelope(ctx, "job-a", raw); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetEnvelope(ctx, "job-a")
	if err != nil || string(got) != string(raw) {
		t.Fatalf("get = %q %v", got, err)
	}
	if _, err := s.GetEnvelope(ctx, "missing"); !errors.Is(err, storeprotocol.ErrNotFound) {
		t.Fatalf("missing: %v", err)
	}
	if err := s.PutEnvelope(ctx, "bad id!", raw); !errors.Is(err, storeprotocol.ErrInvalid) {
		t.Fatalf("bad id: %v", err)
	}
	if err := s.PutEnvelope(ctx, "job-a", nil); !errors.Is(err, storeprotocol.ErrInvalid) {
		t.Fatalf("empty: %v", err)
	}

	jobs, err := s.ListJobsForUser(ctx, storeprotocol.JobsForUserRequest{User: user})
	if err != nil || len(jobs.Jobs) != 1 || jobs.Jobs[0].Spec.ID != "job-a" {
		t.Fatalf("list = %+v %v", jobs, err)
	}
}
