package center

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func mountJobsWebAPI(m *http.ServeMux, web *centeroidc.Web, st *storeclient.Client, viewerOrigin string) {
	m.HandleFunc("GET /v1/jobs", jobsListHandler(web, st))
	m.HandleFunc("GET /v1/jobs/{id}", jobsGetHandler(web, st))
	m.HandleFunc("GET /v1/workspaces/{ws}/agents/{agent}/jobs/{id}", ownerJobDetailsHandler(web, st.Job, viewerOrigin, func(ctx context.Context, ref string) bool {
		envelope, err := st.GetSealed(ctx, ref)
		return err == nil && (envelope.Version == centersecret.EdgeVersion || centersecret.IsTransitWrap(envelope.WrappedKey))
	}))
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
		chatWriteJSON(out, page)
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
		_ = json.NewEncoder(out).Encode(job)
	}
}

// ownerJobDetails is the metadata slice of owner access. Content grants will
// be issued separately; this response never carries sealed envelopes or keys.
type ownerJobDetails struct {
	PreviewViewerURL string                 `json:"preview_viewer_url,omitempty"`
	InputViewerURL   string                 `json:"input_viewer_url,omitempty"`
	ViewerURL        string                 `json:"viewer_url,omitempty"`
	State            storeprotocol.JobState `json:"state"`
	ContentRef       string                 `json:"content_ref,omitempty"`
	LogsRef          string                 `json:"logs_ref,omitempty"`
	ExitCode         *int                   `json:"exit_code,omitempty"`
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
	details := ownerJobDetails{State: job.State, ContentRef: job.Spec.ContentRef, LogsRef: job.Result.LogsRef}
	if viewerOrigin != "" {
		jobPath := "/jobs/" + url.PathEscape(scope.WorkspaceID) + "/" + url.PathEscape(scope.AgentID) + "/" + url.PathEscape(job.Spec.ID)
		if details.ContentRef != "" && canView(r.Context(), details.ContentRef) {
			details.InputViewerURL = viewerOrigin + jobPath + "/input"
		}
		if details.LogsRef != "" && canView(r.Context(), details.LogsRef) {
			details.ViewerURL = viewerOrigin + jobPath
		}
		if details.InputViewerURL != "" || details.ViewerURL != "" {
			details.PreviewViewerURL = viewerOrigin + "/preview" + jobPath
		}
	}
	if job.State == storeprotocol.Finished {
		details.ExitCode = &job.Result.ExitCode
	}
	out.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(out).Encode(details)
}
