package center

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"

	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centertask"
	"github.com/akzj/zeroloop/internal/storeprotocol"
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
	ID            string                `json:"id"`
	ExecutorID    string                `json:"executor_id"`
	ContentRef    string                `json:"content_ref"`
	Authorization centerpolicy.Request  `json:"authorization"`
	Envelope      centertask.Envelope   `json:"envelope"`
	Sealed        centersecret.Envelope `json:"sealed"`
}

func jobSubmitHandler(identity *centeridentity.Authenticator, sched centerschedule.Scheduler, store storeprotocol.SealedJobSubmitter, keys workerSignPubStore, resolve func(context.Context, storeprotocol.ChatOrigin) (storeprotocol.JobScope, error)) http.Handler {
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
		spec := storeprotocol.JobSpec{
			ID: body.ID, ExecutorID: body.ExecutorID, ContentRef: body.ContentRef,
			Authorization: body.Authorization,
		}
		env := body.Envelope
		sealedEnv := body.Sealed
		operation := spec.Authorization.Operation
		scope, err := resolve(r.Context(), storeprotocol.ChatOrigin{
			ChatRef:  storeprotocol.ChatRef{WorkspaceID: spec.Authorization.WorkspaceID, AgentID: spec.Authorization.AgentID},
			WorkerID: principal.Node().ID, EventID: r.Header.Get("X-Zeroloop-Source-Event"),
		})
		if err != nil {
			writeAgentToolError(out, err)
			return
		}
		spec.Authorization.User = scope.User
		spec.SourceEventID = r.Header.Get("X-Zeroloop-Source-Event")
		spec.WorkerID = principal.Node().ID
		if spec.ID == "" || spec.ExecutorID == "" || spec.ContentRef == "" ||
			!sealedEnv.Valid() ||
			env.JobID != spec.ID || env.TargetID != spec.ExecutorID || env.WorkerID != principal.Node().ID ||
			env.ContentHash != centertask.HashContent(sealedEnv.SignedBytes()) ||
			env.Purpose != spec.ContentRef || env.Permission != spec.ContentRef ||
			!((env.Version == centertask.VersionTaskV1 && operation == centerpolicy.OperationTask) || (env.Version == centertask.VersionShellV1 && operation == centerpolicy.OperationShell)) ||
			len(env.Signature) == 0 ||
			spec.Authorization.ExecutorID != spec.ExecutorID ||
			!spec.Authorization.Valid() {
			http.Error(out, "job denied", http.StatusConflict)
			return
		}
		pub, err := keys.WorkerSignKey(r.Context(), env.WorkerID)
		if err != nil && !errors.Is(err, storeprotocol.ErrNotFound) {
			http.Error(out, "job unavailable", http.StatusServiceUnavailable)
			return
		}
		if err != nil || centertask.Verify(pub, env.Payload(), env.Signature, time.Now(), nil) != nil {
			http.Error(out, "job denied", http.StatusConflict)
			return
		}
		if _, err := centerpolicy.Check(r.Context(), sched.Authority, spec.Authorization); err != nil {
			http.Error(out, "job denied", http.StatusConflict)
			return
		}
		spec.ContentHash = hex.EncodeToString(env.ContentHash[:])
		raw, err := centertask.MarshalEnvelope(env)
		if err != nil {
			http.Error(out, "invalid job", http.StatusBadRequest)
			return
		}
		job, err := store.SubmitSealedJob(r.Context(), storeprotocol.SealedJobSubmission{Spec: spec, Envelope: raw, Content: sealedEnv})
		if err != nil {
			switch {
			case errors.Is(err, centerpolicy.ErrDenied), errors.Is(err, storeprotocol.ErrInvalid),
				errors.Is(err, storeprotocol.ErrConflict), errors.Is(err, storeprotocol.ErrFenced):
				http.Error(out, "job denied", http.StatusConflict)
			default:
				http.Error(out, "job unavailable", http.StatusServiceUnavailable)
			}
			return
		}
		if sched.Notify != nil {
			sched.Notify.Hint(centerprotocol.DispatchHint{ExecutorID: spec.ExecutorID})
		}

		out.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(out).Encode(map[string]string{"id": job.Spec.ID, "state": string(job.State)})
	})
}

func jobSignedHandler(identity *centeridentity.Authenticator, st storeprotocol.Dispatch, envelopes envelopeStore) http.Handler {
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
			if errors.Is(err, storeprotocol.ErrNotFound) {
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
			if errors.Is(err, storeprotocol.ErrNotFound) {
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

func jobSealedHandler(identity *centeridentity.Authenticator, st storeprotocol.Dispatch, sealed sealedStore) http.Handler {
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
			if errors.Is(err, storeprotocol.ErrNotFound) {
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
			if errors.Is(err, storeprotocol.ErrNotFound) {
				http.NotFound(out, r)
				return
			}
			http.Error(out, "unavailable", http.StatusServiceUnavailable)
			return
		}
		raw, err := storeprotocol.EncodeSealed(env)
		if err != nil {
			http.Error(out, "unavailable", http.StatusServiceUnavailable)
			return
		}
		out.Header().Set("Content-Type", "application/json")
		_, _ = out.Write(raw)
	})
}

func jobLogsHandler(identity *centeridentity.Authenticator, st storeprotocol.Dispatch, sealed sealedStore) http.Handler {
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
			if errors.Is(err, storeprotocol.ErrNotFound) {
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
			case errors.Is(err, storeprotocol.ErrConflict), errors.Is(err, storeprotocol.ErrInvalid):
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

func mountExecutorJobs(m *http.ServeMux, identity *centeridentity.Authenticator, st storeprotocol.Dispatch, envelopes envelopeStore, sealed sealedStore) {
	m.Handle("GET /v1/jobs/{id}/signed", jobSignedHandler(identity, st, envelopes))
	m.Handle("GET /v1/jobs/{id}/sealed", jobSealedHandler(identity, st, sealed))
	m.Handle("PUT /v1/jobs/{id}/logs", jobLogsHandler(identity, st, sealed))
}
