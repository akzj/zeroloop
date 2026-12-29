package center

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"time"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func webJobDetailsHandler(web *centeroidc.Web, st *storeclient.Client, viewerOrigin string) http.Handler {
	return ownerJobDetailsHandler(web, st.Job, viewerOrigin, func(ctx context.Context, ref string) bool {
		envelope, err := st.GetSealed(ctx, ref)
		return err == nil && (envelope.Version == centersecret.EdgeVersion || centersecret.IsTransitWrap(envelope.WrappedKey))
	})
}

// webJob pins the top-level v1 fields shared by the jobs list and detail page.
// Result stays present for compatibility; its exit code is meaningful only when finished.
type webJob struct {
	ExecutorEnvironment string                  `json:"executor_environment,omitempty"`
	Spec                centerprotocol.JobSpec  `json:"spec"`
	State               centerprotocol.JobState `json:"state"`
	DispatchID          string                  `json:"dispatch_id,omitempty"`
	IssuedTo            centerprotocol.Session  `json:"issued_to"`
	Result              centerprotocol.Result   `json:"result"`
	Deadline            time.Time               `json:"deadline,omitempty"`
	StartBy             time.Time               `json:"start_by,omitzero"`
	CancelRequested     bool                    `json:"cancel_requested,omitempty"`
	OutputBytes         int                     `json:"output_bytes,omitempty"`
}

type webJobPage struct {
	Jobs []webJob `json:"jobs"`
	Next string   `json:"next,omitempty"`
}

func toWebJob(j storeprotocol.Job) webJob {
	return webJob{
		ExecutorEnvironment: j.ExecutorEnvironment, Spec: j.Spec, State: j.State, DispatchID: j.DispatchID, IssuedTo: j.IssuedTo,
		Result: j.Result, Deadline: j.Deadline, StartBy: j.StartBy,
		CancelRequested: j.CancelRequested, OutputBytes: j.OutputBytes,
	}
}

func toWebJobPage(page storeprotocol.JobPage) webJobPage {
	out := webJobPage{Next: page.Next}
	if page.Jobs != nil {
		out.Jobs = make([]webJob, len(page.Jobs))
		for i, j := range page.Jobs {
			out.Jobs[i] = toWebJob(j)
		}
	}
	return out
}

func jobsListHandler(web *centeroidc.Web, st *storeclient.Client) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		sub, ok := chatSessionUser(web, out, r)
		if !ok {
			return
		}
		values := r.URL.Query()
		page, err := st.ListJobsForUser(r.Context(), storeprotocol.JobsForUserRequest{
			User: sub, After: values.Get("after"),
			WorkspaceID: values.Get("workspace_id"), AgentID: values.Get("agent_id"), ExecutorID: values.Get("executor_id"),
		})
		if err != nil {
			chatWriteStoreErr(out, err)
			return
		}
		chatWriteJSON(out, toWebJobPage(page))
	}
}

func jobsGetHandler(web *centeroidc.Web, st *storeclient.Client) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		sub, ok := chatRequireUser(web, out, r)
		if !ok {
			return
		}
		id := r.PathValue("id")
		if id == "" {
			http.NotFound(out, r)
			return
		}
		job, err := st.Job(r.Context(), id)
		if err != nil {
			if errors.Is(err, storeprotocol.ErrNotFound) {
				http.NotFound(out, r)
				return
			}
			http.Error(out, "store unavailable", http.StatusServiceUnavailable)
			return
		}
		if job.Spec.Authorization.User != sub {
			http.Error(out, "forbidden", http.StatusForbidden)
			return
		}
		out.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(out).Encode(toWebJob(job))
	}
}

// ownerJobDetails is the metadata slice of owner access. Content grants will
// be issued separately; this response never carries sealed envelopes or keys.
type ownerJobDetails struct {
	TimedOut            bool                   `json:"timed_out,omitempty"`
	TimeoutSec          int                    `json:"timeout_sec,omitempty"`
	Dispatched          time.Time              `json:"dispatched_at,omitzero"`
	Deadline            time.Time              `json:"lease_until,omitzero"`
	CancelRequested     bool                   `json:"cancel_requested,omitempty"`
	Cancelled           bool                   `json:"cancelled,omitempty"`
	ExecutorEnvironment string                 `json:"executor_environment,omitempty"`
	PreviewViewerURL    string                 `json:"preview_viewer_url,omitempty"`
	InputViewerURL      string                 `json:"input_viewer_url,omitempty"`
	ViewerURL           string                 `json:"viewer_url,omitempty"`
	State               storeprotocol.JobState `json:"state"`
	ContentRef          string                 `json:"content_ref,omitempty"`
	SnapshotBytes       int                    `json:"snapshot_bytes,omitempty"`
	LogsRef             string                 `json:"logs_ref,omitempty"`
	ExitCode            *int                   `json:"exit_code,omitempty"`
}

type jobLookup func(context.Context, string) (storeprotocol.Job, error)

func ownerJobDetailsHandler(web *centeroidc.Web, lookup jobLookup, viewerOrigin string, canView func(context.Context, string) bool) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Cache-Control", "no-store")
		owner, ok := chatRequireUser(web, out, r)
		if !ok {
			return
		}
		serveOwnerJobDetails(out, r, owner, lookup, viewerOrigin, canView)
	}
}

func serveOwnerJobDetails(out http.ResponseWriter, r *http.Request, owner centerpolicy.Subject, lookup jobLookup, viewerOrigin string, canView func(context.Context, string) bool) {
	scope := storeprotocol.JobScope{User: owner, WorkspaceID: r.PathValue("ws"), AgentID: r.PathValue("agent")}
	id := r.PathValue("id")
	if id == "" || scope.WorkspaceID == "" || scope.AgentID == "" {
		http.NotFound(out, r)
		return
	}
	job, err := lookup(r.Context(), id)
	if errors.Is(err, storeprotocol.ErrNotFound) || errors.Is(err, storeprotocol.ErrInvalid) || (err == nil && (job.Spec.ID != id || !scope.Owns(job))) {
		// Keep missing and out-of-scope IDs indistinguishable to the caller.
		http.NotFound(out, r)
		return
	}
	if err != nil {
		http.Error(out, "store unavailable", http.StatusServiceUnavailable)
		return
	}
	details := ownerJobDetails{CancelRequested: job.CancelRequested, Cancelled: job.Result.Cancelled, ExecutorEnvironment: job.ExecutorEnvironment, State: job.State, ContentRef: job.Spec.ContentRef, SnapshotBytes: job.OutputBytes}
	details.TimeoutSec = job.Spec.TimeoutSec
	details.TimedOut = job.Result.TimedOut
	if !job.StartBy.IsZero() {
		details.Dispatched = job.StartBy.Add(-centerprotocol.ExecutorStartWindow)
		details.Deadline = job.Deadline
	}
	if job.State == storeprotocol.Finished {
		details.LogsRef = job.Result.LogsRef
		details.ExitCode = &job.Result.ExitCode
	}

	if viewerOrigin != "" {
		jobPath := "/jobs/" + url.PathEscape(scope.WorkspaceID) + "/" + url.PathEscape(scope.AgentID) + "/" + url.PathEscape(job.Spec.ID)
		if details.ContentRef != "" && canView(r.Context(), details.ContentRef) {
			details.InputViewerURL = viewerOrigin + jobPath + "/input"
		}
		if details.LogsRef != "" && canView(r.Context(), details.LogsRef) {
			details.ViewerURL = viewerOrigin + jobPath
		}
		if details.InputViewerURL != "" || details.ViewerURL != "" || details.SnapshotBytes > 0 {
			details.PreviewViewerURL = viewerOrigin + "/preview" + jobPath
		}
	}

	out.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(out).Encode(details)
}

type ownerJobStatus struct {
	ID              string                 `json:"id"`
	ExecutorID      string                 `json:"executor_id"`
	State           storeprotocol.JobState `json:"state"`
	OutputBytes     int                    `json:"output_bytes"`
	CancelRequested bool                   `json:"cancel_requested"`
	Cancelled       bool                   `json:"cancelled"`
}

func jobStatusForOwner(j storeprotocol.Job) ownerJobStatus {
	return ownerJobStatus{ID: j.Spec.ID, ExecutorID: j.Spec.ExecutorID, State: j.State, OutputBytes: j.OutputBytes, CancelRequested: j.CancelRequested, Cancelled: j.Result.Cancelled}
}

func ownerJobs(web *centeroidc.Web, st *storeclient.Client, origin string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, ok := chatSessionUser(web, w, r)
		if !ok {
			return
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || r.URL.ForceQuery || (r.URL.RawQuery != "" && (r.Method != http.MethodGet || len(query) != 1 || len(query["after"]) != 1)) {
			http.Error(w, "invalid job query", 400)
			return
		}
		scope := storeprotocol.JobScope{User: owner, WorkspaceID: r.PathValue("ws"), AgentID: r.PathValue("agent")}
		if scope.WorkspaceID == "" || scope.AgentID == "" {
			http.NotFound(w, r)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		if r.Method == http.MethodPost {
			if !validJobCommand(w, r, origin) {
				return
			}
			id := r.PathValue("id")
			job, err := st.Job(ctx, id)
			if errors.Is(err, storeprotocol.ErrInvalid) || err == nil && (job.Spec.ID != id || !scope.Owns(job)) {
				http.NotFound(w, r)
				return
			}
			if err != nil {
				chatWriteStoreErr(w, err)
				return
			}
			scope.ExecutorID = job.Spec.ExecutorID
			job, err = st.CancelAgentJob(ctx, scope, id)
			if err != nil {
				chatWriteStoreErr(w, err)
				return
			}
			chatWriteJSON(w, jobStatusForOwner(job))
			return
		}
		agents, err := st.ListAgents(ctx, owner, scope.WorkspaceID)
		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		found := false
		for _, a := range agents {
			if a.ID == scope.AgentID {
				found = true
				break
			}
		}
		if !found {
			http.NotFound(w, r)
			return
		}
		page, err := st.ListJobsForUser(ctx, storeprotocol.JobsForUserRequest{User: owner, WorkspaceID: scope.WorkspaceID, AgentID: scope.AgentID, After: query.Get("after"), Unresolved: true})
		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		jobs := make([]ownerJobStatus, 0, len(page.Jobs))
		for _, job := range page.Jobs {
			jobs = append(jobs, jobStatusForOwner(job))
		}
		chatWriteJSON(w, map[string]any{"jobs": jobs, "next": page.Next})
	}
}

func validJobCommand(w http.ResponseWriter, r *http.Request, origin string) bool {
	if origin == "" || r.Header.Get("Origin") != origin || r.Header.Get("Content-Type") != "application/json" {
		http.Error(w, "invalid command origin", 403)
		return false
	}
	var body map[string]json.RawMessage
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024))
	if dec.Decode(&body) != nil || body == nil || len(body) != 0 || dec.Decode(&body) != io.EOF {
		http.Error(w, "expected empty JSON object", 400)
		return false
	}
	return true
}
