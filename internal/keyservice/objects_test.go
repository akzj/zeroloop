package keyservice

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/internal/centerprotocol"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
)

func TestTaskInputAndSnapshotRolesAndBinding(t *testing.T) {
	owner := centerpolicy.Subject{Issuer: "https://issuer.example", ID: "owner"}
	store := memoryStore{sealed: map[string]centersecret.Envelope{}, jobs: map[string]centerprotocol.Job{}, jobReads: map[string]centerprotocol.JobRead{}}
	s, err := Open(filepath.Join(t.TempDir(), "state.json"), "key", testWorkspaces{
		"ws": {WorkerID: "worker-a", Owner: owner},
	}, map[string]bool{"exec-a": true, "exec-b": true}, testTransit{}, store)
	if err != nil {
		t.Fatal(err)
	}
	tokens := map[string]string{
		"worker": strings.Repeat("a", 32), "executor": strings.Repeat("b", 32),
		"other-worker": strings.Repeat("c", 32), "other-executor": strings.Repeat("d", 32),
		"viewer": strings.Repeat("e", 32),
	}
	handler, err := s.Routes([]Caller{
		{Identity{Worker, "worker-a"}, tokens["worker"]},
		{Identity{Executor, "exec-a"}, tokens["executor"]},
		{Identity{Worker, "worker-b"}, tokens["other-worker"]},
		{Identity{Executor, "exec-b"}, tokens["other-executor"]},
		{Identity{Viewer, ""}, tokens["viewer"]},
	})
	if err != nil {
		t.Fatal(err)
	}
	call := func(role, op string, input apiRequest, want int) apiResponse {
		t.Helper()
		raw, err := json.Marshal(input)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/v1/"+op, bytes.NewReader(raw))
		r.Header.Set("Authorization", "Bearer "+tokens[role])
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s HTTP %d, want %d", role, op, w.Code, want)
		}
		var out apiResponse
		if w.Code == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}

	job := Job{ID: "job", Workspace: "ws", Agent: "agent.v1", Executor: "exec-a"}
	script := bytes.Repeat([]byte(" "), centerprotocol.MaxShellBytes)
	input := apiRequest{Job: job, ContentRef: "object-1", Output: script}
	call("other-worker", "seal-input", input, http.StatusForbidden)
	call("viewer", "seal-input", input, http.StatusForbidden)
	sealedScript := call("worker", "seal-input", input, http.StatusOK).Envelope
	openInput := apiRequest{Job: Job{ID: job.ID}, ContentRef: "object-1", Envelope: sealedScript}
	call("other-executor", "open-input", openInput, http.StatusForbidden)
	call("worker", "open-input", openInput, http.StatusForbidden)
	if clear := call("executor", "open-input", openInput, http.StatusOK).Output; !bytes.Equal(clear, script) {
		t.Fatal("script did not round trip at the request size limit")
	}
	changedRef := openInput
	changedRef.ContentRef = "object-2"
	call("executor", "open-input", changedRef, http.StatusForbidden)

	wsInput := apiRequest{User: owner, Job: job}
	call("viewer", "read-input", wsInput, http.StatusNotFound)
	store.jobs[job.ID] = centerprotocol.Job{Spec: centerprotocol.JobSpec{
		ID: job.ID, ContentRef: input.ContentRef, ExecutorID: job.Executor,
		Authorization: centerpolicy.Request{User: owner, WorkspaceID: job.Workspace, AgentID: job.Agent},
	}}
	store.sealed[input.ContentRef] = sealedScript
	if clear := call("viewer", "read-input", wsInput, http.StatusOK).Output; !bytes.Equal(clear, script) {
		t.Fatal("owner received different task input")
	}
	other := wsInput
	other.User.ID = "someone-else"
	call("viewer", "read-input", other, http.StatusForbidden)
	other = wsInput
	other.Job.Workspace = "other"
	call("viewer", "read-input", other, http.StatusForbidden)
	call("executor", "read-input", wsInput, http.StatusForbidden)
	call("worker", "read-input", wsInput, http.StatusForbidden)
	swapped := store.jobs[job.ID]
	swapped.Spec.ContentRef = "object-2"
	store.jobs[job.ID] = swapped
	store.sealed["object-2"] = sealedScript
	call("viewer", "read-input", wsInput, http.StatusForbidden)

	output := []byte("running output")
	sealedOutput := call("executor", "seal-snapshot", apiRequest{Job: Job{ID: job.ID}, Output: output}, http.StatusOK).Envelope
	openOutput := apiRequest{Job: job, Envelope: sealedOutput}
	call("other-worker", "open-snapshot", openOutput, http.StatusForbidden)
	call("executor", "open-snapshot", openOutput, http.StatusForbidden)
	call("viewer", "open-snapshot", openOutput, http.StatusForbidden)
	if clear := call("worker", "open-snapshot", openOutput, http.StatusOK).Output; !bytes.Equal(clear, output) {
		t.Fatal("snapshot did not round trip")
	}
	wrongAgent := openOutput
	wrongAgent.Job.Agent = "another-agent"
	call("worker", "open-snapshot", wrongAgent, http.StatusForbidden)
	wrongKind := openOutput
	wrongKind.Envelope = sealedScript
	call("worker", "open-snapshot", wrongKind, http.StatusForbidden)

	view := centerprotocol.JobRead{Job: store.jobs[job.ID]}
	view.Job.State = centerprotocol.Accepted
	store.jobReads[job.ID] = view
	assertOutput := func(kind OwnerOutputKind, state centerprotocol.JobState, data string) {
		t.Helper()
		got := call("viewer", "read-owner-output", wsInput, http.StatusOK).OwnerOutput
		if got == nil || got.Kind != kind || got.State != state || string(got.Data) != data {
			t.Fatalf("owner output = %+v, want %s %s %q", got, kind, state, data)
		}
	}
	assertOutput(OutputNone, centerprotocol.Accepted, "")
	view.Job.OutputBytes = len(output)
	view.Output = &sealedOutput
	store.jobReads[job.ID] = view
	assertOutput(OutputSnapshot, centerprotocol.Accepted, string(output))
	call("worker", "read-owner-output", wsInput, http.StatusForbidden)
	call("executor", "read-owner-output", wsInput, http.StatusForbidden)
	wrong := wsInput
	wrong.User.Issuer = "https://other-issuer.example"
	call("viewer", "read-owner-output", wrong, http.StatusForbidden)
	wrong = wsInput
	wrong.Job.Agent = "another-agent"
	call("viewer", "read-owner-output", wrong, http.StatusForbidden)
	wrong = wsInput
	wrong.Job.Workspace = "wrong-workspace"
	call("viewer", "read-owner-output", wrong, http.StatusForbidden)

	result := call("executor", "seal", apiRequest{Job: Job{ID: job.ID}, Output: []byte("finished")}, http.StatusOK).Envelope
	store.sealed[job.ID+"-logs"] = result
	view.Job.State = centerprotocol.ResultUnknown
	store.jobReads[job.ID] = view
	assertOutput(OutputSnapshot, centerprotocol.ResultUnknown, string(output))
	view.Job.State = centerprotocol.Finished
	view.Job.Result.LogsRef = job.ID + "-logs"
	store.jobReads[job.ID] = view
	assertOutput(OutputFinal, centerprotocol.Finished, "finished")
	delete(store.sealed, job.ID+"-logs")
	assertOutput(OutputSnapshot, centerprotocol.Finished, string(output))
	view.Job.OutputBytes++
	store.jobReads[job.ID] = view
	call("viewer", "read-owner-output", wsInput, http.StatusServiceUnavailable)
}
