package main

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centerstoreunix"
)

func mountJobsWebAPI(m *http.ServeMux, web *centeroidc.Web, st *centerstoreunix.Client) {
	m.HandleFunc("GET /v1/jobs", jobsListHandler(web, st))
	m.HandleFunc("GET /v1/jobs/{id}", jobsGetHandler(web, st))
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
