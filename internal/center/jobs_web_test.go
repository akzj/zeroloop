package center

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestOwnerJobDetails(t *testing.T) {
	owner := centerpolicy.Subject{Issuer: "test-issuer", ID: "owner"}
	job := storeprotocol.Job{
		Spec: storeprotocol.JobSpec{ID: "job1", ContentRef: "sealed-input", SourceEventID: "internal-event", Authorization: centerpolicy.Request{
			User: owner, WorkspaceID: "workspace", AgentID: "agent",
		}},
		State: storeprotocol.Finished, Result: storeprotocol.Result{LogsRef: "sealed-logs"},
	}
	for _, tt := range []struct {
		name             string
		sub              centerpolicy.Subject
		workspace, agent string
		lookupErr        error
		status           int
	}{
		{"owner", owner, "workspace", "agent", nil, http.StatusOK},
		{"other user", centerpolicy.Subject{Issuer: owner.Issuer, ID: "other"}, "workspace", "agent", nil, http.StatusNotFound},
		{"different issuer", centerpolicy.Subject{Issuer: "other", ID: owner.ID}, "workspace", "agent", nil, http.StatusNotFound},
		{"other workspace", owner, "other", "agent", nil, http.StatusNotFound},
		{"other agent", owner, "workspace", "other", nil, http.StatusNotFound},
		{"missing job", owner, "workspace", "agent", storeprotocol.ErrNotFound, http.StatusNotFound},
		{"store unavailable", owner, "workspace", "agent", errors.New("internal detail"), http.StatusServiceUnavailable},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.HandleFunc("GET /v1/workspaces/{ws}/agents/{agent}/jobs/{id}", func(w http.ResponseWriter, r *http.Request) {
				serveOwnerJobDetails(w, r, tt.sub, func(_ context.Context, id string) (storeprotocol.Job, error) {
					if id != "job1" {
						t.Fatalf("unexpected lookup: %q", id)
					}
					return job, tt.lookupErr
				}, "https://viewer.example.test", func(_ context.Context, ref string) bool { return ref == "sealed-logs" || ref == "sealed-input" })
			})
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequest("GET", "/v1/workspaces/"+tt.workspace+"/agents/"+tt.agent+"/jobs/job1", nil))
			if w.Code != tt.status {
				t.Fatalf("status = %d, body = %q", w.Code, w.Body.String())
			}
			if tt.status == http.StatusOK {
				const want = `{"preview_viewer_url":"https://viewer.example.test/preview/jobs/workspace/agent/job1","input_viewer_url":"https://viewer.example.test/jobs/workspace/agent/job1/input","viewer_url":"https://viewer.example.test/jobs/workspace/agent/job1","state":"finished","content_ref":"sealed-input","logs_ref":"sealed-logs","exit_code":0}`
				if got := strings.TrimSpace(w.Body.String()); got != want {
					t.Fatalf("details = %q, want %q", got, want)
				}
			} else if strings.Contains(w.Body.String(), "sealed-") || strings.Contains(w.Body.String(), "internal detail") {
				t.Fatalf("failure disclosed internal data: %q", w.Body.String())
			}
		})
	}
}

func TestWebJobPageV1(t *testing.T) {
	job := storeprotocol.Job{Spec: storeprotocol.JobSpec{ID: "job"}, State: storeprotocol.Finished, DispatchID: "dispatch", Result: storeprotocol.Result{ExitCode: 1, LogsRef: "final"}, StartBy: time.Unix(42, 0).UTC(), CancelRequested: true, OutputBytes: 13}
	job.IssuedTo.ExecutorID = "executor"
	job.Deadline = job.StartBy.Add(time.Minute)
	for _, page := range []storeprotocol.JobPage{{}, {Jobs: []storeprotocol.Job{}}, {Jobs: []storeprotocol.Job{job, {}}, Next: "next"}} {
		want, err := json.Marshal(page)
		if err != nil {
			t.Fatal(err)
		}
		got, err := json.Marshal(toWebJobPage(page))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Fatalf("v1 jobs response changed: got %s, want %s", got, want)
		}
	}
}

func TestOwnerPreviewBeforeFinish(t *testing.T) {
	owner := centerpolicy.Subject{Issuer: "issuer", ID: "user"}
	job := storeprotocol.Job{Spec: storeprotocol.JobSpec{ID: "job", Authorization: centerpolicy.Request{User: owner, WorkspaceID: "ws", AgentID: "agent"}}, State: "accepted", OutputBytes: 12, Result: storeprotocol.Result{LogsRef: "uncommitted"}}
	r := httptest.NewRequest("GET", "/", nil)
	r.SetPathValue("ws", "ws")
	r.SetPathValue("agent", "agent")
	r.SetPathValue("id", "job")
	w := httptest.NewRecorder()
	serveOwnerJobDetails(w, r, owner, func(context.Context, string) (storeprotocol.Job, error) { return job, nil }, "https://viewer.example.test", func(context.Context, string) bool { return true })
	var view ownerJobDetails
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if view.PreviewViewerURL == "" || view.SnapshotBytes != 12 || view.ExitCode != nil || view.LogsRef != "" || view.ViewerURL != "" {
		t.Fatalf("unexpected preview: %+v", view)
	}
}

func TestJobCommandRequiresSameOriginAndEmptyObject(t *testing.T) {
	const origin = "https://center.test"
	for _, tc := range []struct {
		origin, body string
		code         int
	}{
		{origin, "{}", 200}, {"https://other.test", "{}", 403}, {"", "{}", 403}, {origin, "null", 400}, {origin, "{}{}", 400}, {origin, `{"executor_id":"other"}`, 400},
	} {
		req := httptest.NewRequest("POST", origin+"/cancel", strings.NewReader(tc.body))
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		if validJobCommand(w, req, origin) != (tc.code == 200) || w.Code != tc.code {
			t.Errorf("%+v: %d", tc, w.Code)
		}
	}
}
