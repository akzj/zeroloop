package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centerstoreunix"
)

func mountJobsWebAPI(m *http.ServeMux, web *centeroidc.Web, st *centerstoreunix.Client) {
	m.HandleFunc("GET /v1/jobs", jobsListHandler(web, st))
	m.HandleFunc("GET /v1/jobs/{id}", jobsGetHandler(web, st))
	m.HandleFunc("GET /v1/workspaces/{ws}/agents/{agent}/jobs/{id}", ownerJobDetailsHandler(web, st.Job))
}

func jobsListHandler(web *centeroidc.Web, st *centerstoreunix.Client) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		sub, ok := chatRequireUser(web, out, r)
		if !ok {
			return
		}
		jobs, err := st.ListJobsForUser(r.Context(), sub)
		if err != nil {
			http.Error(out, "store unavailable", http.StatusServiceUnavailable)
			return
		}
		if jobs == nil {
			jobs = []centerstore.Job{}
		}
		out.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(out).Encode(jobs)
	}
}

func jobsGetHandler(web *centeroidc.Web, st *centerstoreunix.Client) http.HandlerFunc {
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
			if errors.Is(err, centerstore.ErrNotFound) {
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
	State      centerstore.JobState `json:"state"`
	ContentRef string               `json:"content_ref,omitempty"`
	LogsRef    string               `json:"logs_ref,omitempty"`
	ExitCode   *int                 `json:"exit_code,omitempty"`
}

type jobLookup func(context.Context, string) (centerstore.Job, error)

func ownerJobDetailsHandler(web *centeroidc.Web, lookup jobLookup) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Cache-Control", "no-store")
		owner, ok := chatRequireUser(web, out, r)
		if !ok {
			return
		}
		serveOwnerJobDetails(out, r, owner, lookup)
	}
}

func serveOwnerJobDetails(out http.ResponseWriter, r *http.Request, owner centerpolicy.Subject, lookup jobLookup) {
	scope := centerstore.JobScope{User: owner, WorkspaceID: r.PathValue("ws"), AgentID: r.PathValue("agent")}
	id := r.PathValue("id")
	if id == "" || scope.WorkspaceID == "" || scope.AgentID == "" {
		http.NotFound(out, r)
		return
	}
	job, err := lookup(r.Context(), id)
	if errors.Is(err, centerstore.ErrNotFound) || errors.Is(err, centerstore.ErrInvalid) || (err == nil && (job.Spec.ID != id || !scope.Owns(job))) {
		// Keep missing and out-of-scope IDs indistinguishable to the caller.
		http.NotFound(out, r)
		return
	}
	if err != nil {
		http.Error(out, "store unavailable", http.StatusServiceUnavailable)
		return
	}
	details := ownerJobDetails{State: job.State, ContentRef: job.Spec.ContentRef, LogsRef: job.Result.LogsRef}
	if job.State == centerstore.Finished {
		details.ExitCode = &job.Result.ExitCode
	}
	out.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(out).Encode(details)
}
