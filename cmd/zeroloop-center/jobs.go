package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerschedule"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centertask"
)

type envelopeStore interface {
	PutEnvelope(ctx context.Context, jobID string, raw []byte) error
	GetEnvelope(ctx context.Context, jobID string) ([]byte, error)
}

type sealedStore interface {
	PutSealed(ctx context.Context, id string, env centersecret.Envelope) error
	GetSealed(ctx context.Context, id string) (centersecret.Envelope, error)
}

type jobSubmitBody struct {
	ID            string                 `json:"id"`
	ExecutorID    string                 `json:"executor_id"`
	ContentRef    string                 `json:"content_ref"`
	Authorization centerpolicy.Request   `json:"authorization"`
	Envelope      centertask.Envelope    `json:"envelope"`
	Sealed        centersecret.Envelope  `json:"sealed"`
}

func jobSubmitHandler(identity *centeridentity.Authenticator, sched centerschedule.Scheduler, envelopes envelopeStore, sealed sealedStore) http.Handler {
	return http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Cache-Control", "no-store")
		if r.TLS == nil || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.Error(out, "HTTPS and a query-free URL required", http.StatusBadRequest)
			return
		}
		principal, err := identity.Verify(r.Context(), *r.TLS)
		if err != nil || principal.Node().Role != centeridentity.Worker {
			http.Error(out, "node not admitted", http.StatusForbidden)
			return
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
		dec.DisallowUnknownFields()
		var body jobSubmitBody
		if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(out, "invalid job", http.StatusBadRequest)
			return
		}
		spec := centerstore.JobSpec{
			ID: body.ID, ExecutorID: body.ExecutorID, ContentRef: body.ContentRef,
			Authorization: body.Authorization,
		}
		env := body.Envelope
		sealedEnv := body.Sealed
		if spec.ID == "" || spec.ExecutorID == "" || spec.ContentRef == "" ||
			len(sealedEnv.Ciphertext) == 0 || len(sealedEnv.Nonce) == 0 || len(sealedEnv.WrappedKey) == 0 ||
			env.JobID != spec.ID || env.TargetID != spec.ExecutorID ||
			env.ContentHash != centertask.HashContent(sealedEnv.Ciphertext) ||
			env.Purpose != spec.ContentRef || env.Permission != spec.ContentRef ||
			env.Version != "v1" || len(env.Signature) == 0 ||
			spec.Authorization.ExecutorID != spec.ExecutorID ||
			spec.Authorization.Operation != "task" {
			http.Error(out, "job denied", http.StatusConflict)
			return
		}
		// Persist ciphertext before the job becomes claimable so Center never
		// advertises a content_ref without a sealed object.
		if err := sealed.PutSealed(r.Context(), spec.ContentRef, sealedEnv); err != nil {
			switch {
			case errors.Is(err, centerstore.ErrConflict), errors.Is(err, centerstore.ErrInvalid):
				http.Error(out, "job denied", http.StatusConflict)
			default:
				http.Error(out, "job unavailable", http.StatusServiceUnavailable)
			}
			return
		}
		job, err := sched.Submit(r.Context(), spec)
		if err != nil {
			switch {
			case errors.Is(err, centerpolicy.ErrDenied), errors.Is(err, centerstore.ErrInvalid),
				errors.Is(err, centerstore.ErrConflict), errors.Is(err, centerstore.ErrFenced):
				http.Error(out, "job denied", http.StatusConflict)
			default:
				http.Error(out, "job unavailable", http.StatusServiceUnavailable)
			}
			return
		}
		raw, err := centertask.MarshalEnvelope(env)
		if err != nil {
			http.Error(out, "job unavailable", http.StatusServiceUnavailable)
			return
		}
		if err := envelopes.PutEnvelope(r.Context(), job.Spec.ID, raw); err != nil {
			http.Error(out, "job unavailable", http.StatusServiceUnavailable)
			return
		}
		out.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(out).Encode(map[string]string{"id": job.Spec.ID, "state": string(job.State)})
	})
}

func jobSignedHandler(identity *centeridentity.Authenticator, st centerstore.Dispatch, envelopes envelopeStore) http.Handler {
	return http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Cache-Control", "no-store")
		if r.TLS == nil || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.Error(out, "HTTPS and a query-free URL required", http.StatusBadRequest)
			return
		}
		principal, err := identity.Verify(r.Context(), *r.TLS)
		if err != nil || principal.Node().Role != centeridentity.Executor {
			http.Error(out, "node not admitted", http.StatusForbidden)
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
			http.Error(out, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if job.Spec.ExecutorID != principal.Node().ID {
			http.Error(out, "forbidden", http.StatusForbidden)
			return
		}
		raw, err := envelopes.GetEnvelope(r.Context(), id)
		if err != nil {
			if errors.Is(err, centerstore.ErrNotFound) {
				http.NotFound(out, r)
				return
			}
			http.Error(out, "unavailable", http.StatusServiceUnavailable)
			return
		}
		out.Header().Set("Content-Type", "application/json")
		_, _ = out.Write(raw)
	})
}

func jobSealedHandler(identity *centeridentity.Authenticator, st centerstore.Dispatch, sealed sealedStore) http.Handler {
	return http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Cache-Control", "no-store")
		if r.TLS == nil || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.Error(out, "HTTPS and a query-free URL required", http.StatusBadRequest)
			return
		}
		principal, err := identity.Verify(r.Context(), *r.TLS)
		if err != nil || principal.Node().Role != centeridentity.Executor {
			http.Error(out, "node not admitted", http.StatusForbidden)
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
			http.Error(out, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if job.Spec.ExecutorID != principal.Node().ID {
			http.Error(out, "forbidden", http.StatusForbidden)
			return
		}
		env, err := sealed.GetSealed(r.Context(), job.Spec.ContentRef)
		if err != nil {
			if errors.Is(err, centerstore.ErrNotFound) {
				http.NotFound(out, r)
				return
			}
			http.Error(out, "unavailable", http.StatusServiceUnavailable)
			return
		}
		raw, err := centerstore.EncodeSealed(env)
		if err != nil {
			http.Error(out, "unavailable", http.StatusServiceUnavailable)
			return
		}
		out.Header().Set("Content-Type", "application/json")
		_, _ = out.Write(raw)
	})
}

func jobLogsHandler(identity *centeridentity.Authenticator, st centerstore.Dispatch, sealed sealedStore) http.Handler {
	return http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Cache-Control", "no-store")
		if r.TLS == nil || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.Error(out, "HTTPS and a query-free URL required", http.StatusBadRequest)
			return
		}
		principal, err := identity.Verify(r.Context(), *r.TLS)
		if err != nil || principal.Node().Role != centeridentity.Executor {
			http.Error(out, "node not admitted", http.StatusForbidden)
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
			http.Error(out, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if job.Spec.ExecutorID != principal.Node().ID {
			http.Error(out, "forbidden", http.StatusForbidden)
			return
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
		dec.DisallowUnknownFields()
		var body centersecret.Envelope
		if dec.Decode(&body) != nil || dec.Decode(new(any)) != io.EOF {
			http.Error(out, "invalid sealed log", http.StatusBadRequest)
			return
		}
		logsRef := id + "-logs"
		if err := sealed.PutSealed(r.Context(), logsRef, body); err != nil {
			switch {
			case errors.Is(err, centerstore.ErrConflict), errors.Is(err, centerstore.ErrInvalid):
				http.Error(out, "logs denied", http.StatusConflict)
			default:
				http.Error(out, "unavailable", http.StatusServiceUnavailable)
			}
			return
		}
		out.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(out).Encode(map[string]string{"logs_ref": logsRef})
	})
}

func jobStatusHandler(identity *centeridentity.Authenticator, st centerstore.Dispatch) http.Handler {
	return http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		out.Header().Set("Cache-Control", "no-store")
		if r.TLS == nil || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.Error(out, "HTTPS and a query-free URL required", http.StatusBadRequest)
			return
		}
		principal, err := identity.Verify(r.Context(), *r.TLS)
		if err != nil || principal.Node().Role != centeridentity.Worker {
			http.Error(out, "node not admitted", http.StatusForbidden)
			return
		}
		id := r.PathValue("id")
		job, err := st.Job(r.Context(), id)
		if err != nil {
			if errors.Is(err, centerstore.ErrNotFound) {
				http.NotFound(out, r)
				return
			}
			http.Error(out, "unavailable", http.StatusServiceUnavailable)
			return
		}
		out.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(out).Encode(job)
	})
}

func mountWorkerJobs(m *http.ServeMux, identity *centeridentity.Authenticator, sched centerschedule.Scheduler, envelopes envelopeStore, sealed sealedStore) {
	m.Handle("POST /v1/jobs", jobSubmitHandler(identity, sched, envelopes, sealed))
	m.Handle("GET /v1/jobs/{id}", jobStatusHandler(identity, sched.Store))
}

func mountExecutorJobs(m *http.ServeMux, identity *centeridentity.Authenticator, st centerstore.Dispatch, envelopes envelopeStore, sealed sealedStore) {
	m.Handle("GET /v1/jobs/{id}/signed", jobSignedHandler(identity, st, envelopes))
	m.Handle("GET /v1/jobs/{id}/sealed", jobSealedHandler(identity, st, sealed))
	m.Handle("PUT /v1/jobs/{id}/logs", jobLogsHandler(identity, st, sealed))
}
