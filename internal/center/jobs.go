package center

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/akzj/zeroloop/internal/center/centerschedule"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centertask"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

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
		spec.TimeoutSec = env.TimeoutSec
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
			env.Version != centertask.VersionShellV1 || operation != centerpolicy.OperationShell ||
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
		spec.FileOperation = env.ParamsHash == centertask.FileParamsHash()
		spec.ContentHash = hex.EncodeToString(env.ContentHash[:])
		raw, err := centertask.MarshalEnvelope(env)
		if err != nil {
			http.Error(out, "invalid job", http.StatusBadRequest)
			return
		}
		job, err := store.SubmitSealedJob(r.Context(), storeprotocol.SealedJobSubmission{Immediate: r.Header.Get("X-Zeroloop-Dispatch") == "immediate", Spec: spec, Envelope: raw, Content: sealedEnv})
		if err != nil {
			switch {
			case errors.Is(err, storeprotocol.ErrExecutorBusy):
				out.Header().Set("X-Zeroloop-Dispatch", "busy")
				http.Error(out, "executor full", http.StatusTooManyRequests)
			case errors.Is(err, storeprotocol.ErrExecutorOffline):
				http.Error(out, "executor unavailable", http.StatusFailedDependency)
			case errors.Is(err, storeprotocol.ErrJobBudget):
				http.Error(out, "workspace job limit reached", http.StatusTooManyRequests)
			case errors.Is(err, centerpolicy.ErrDenied), errors.Is(err, storeprotocol.ErrInvalid),
				errors.Is(err, storeprotocol.ErrConflict), errors.Is(err, storeprotocol.ErrFenced):
				http.Error(out, "job denied", http.StatusConflict)
			default:
				http.Error(out, "job unavailable", http.StatusServiceUnavailable)
			}
			return
		}
		out.Header().Set("Content-Type", "application/json")
		slog.Info("job.submitted", "center_id", sched.CenterID, "source_event_id", job.Spec.SourceEventID, "worker_id", job.Spec.WorkerID, "executor_id", job.Spec.ExecutorID, "job_id", job.Spec.ID)
		_ = json.NewEncoder(out).Encode(map[string]string{"id": job.Spec.ID, "state": string(job.State)})
	})
}

// Uploading the sealed logs returns a reference. Only the executor Result frame
// commits the exit code and logs reference through Finish.
func uploadFinalLogsHandler(identity *centeridentity.Authenticator, st storeprotocol.Dispatch, sealed sealedStore) http.Handler {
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

// A published snapshot updates the preview, not the final result.
func publishOutputSnapshotHandler(identity *centeridentity.Authenticator, st *storeclient.Client) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.TLS == nil || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		p, err := identity.Verify(r.Context(), *r.TLS)
		if err != nil {
			http.Error(w, "node not admitted", http.StatusForbidden)
			return
		}
		var q storeprotocol.JobOutputUpdate
		if err := servicehttp.Decode(r.Body, 192<<10, &q); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		q.ExecutorID = p.Node().ID
		q.JobID = r.PathValue("id")
		result, err := st.PublishJobOutput(r.Context(), q)
		if err != nil {
			writeAgentToolError(w, err)
			return
		}
		chatWriteJSON(w, result)
	})
}
