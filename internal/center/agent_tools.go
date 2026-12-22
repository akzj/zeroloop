package center

import (
	"errors"
	"net/http"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centerstoreunix"
	"github.com/akzj/zeroloop/internal/servicehttp"
)

func agentToolsHandler(identity *centeridentity.Authenticator, st *centerstoreunix.Client) http.Handler {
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
		var q struct {
			centerstore.ChatRef
			ExecutorID string `json:"executor_id"`
			JobID      string `json:"job_id"`
			Recipient  string `json:"id"`
			Message    string `json:"message"`
			DeliveryID string `json:"delivery_id"`
		}
		if err := servicehttp.Decode(r.Body, 24<<10, &q); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		scope, err := st.ResolveAgentScope(ctx, centerstore.ChatOrigin{
			ChatRef: q.ChatRef, WorkerID: p.Node().ID, EventID: r.Header.Get("X-Zeroloop-Source-Event"),
		})
		if err != nil {
			writeAgentToolError(w, err)
			return
		}
		scope.ExecutorID = q.ExecutorID
		var result any
		switch r.PathValue("action") {
		case centerprotocol.ToolJobs:
			result, err = st.JobsForAgent(ctx, scope)
		case centerprotocol.ToolListExecutors:
			result, err = st.ExecutorsForAgent(ctx, scope)
		case centerprotocol.ToolCancelJob:
			result, err = st.CancelAgentJob(ctx, scope, q.JobID)
		case centerprotocol.ToolReadJob:
			result, err = st.ReadAgentJob(ctx, centerstore.JobReadRequest{Scope: scope, ID: q.JobID})
		case centerprotocol.ToolSendTo:
			result, err = sendAgentMessage(ctx, st, scope, q.Recipient, q.Message, q.DeliveryID)
		default:
			http.NotFound(w, r)
			return
		}
		if err != nil {
			writeAgentToolError(w, err)
			return
		}
		chatWriteJSON(w, result)
	})
}

func recordToolCallHandler(identity *centeridentity.Authenticator, st *centerstoreunix.Client) http.Handler {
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
		var q struct {
			centerstore.ChatRef
			centerstore.ToolCallUpdate
		}
		if err := servicehttp.Decode(r.Body, 4<<10, &q); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		origin := centerstore.ChatOrigin{ChatRef: q.ChatRef, WorkerID: p.Node().ID, EventID: r.Header.Get("X-Zeroloop-Source-Event")}
		result, err := st.RecordToolCall(r.Context(), origin, q.ToolCallUpdate)
		if err != nil {
			writeAgentToolError(w, err)
			return
		}
		chatWriteJSON(w, result)
	})
}

func writeAgentToolError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, centerstore.ErrNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, centerstore.ErrInvalid):
		http.Error(w, "invalid request", http.StatusBadRequest)
	case errors.Is(err, centerstore.ErrConflict), errors.Is(err, centerstore.ErrFenced):
		http.Error(w, "request denied", http.StatusConflict)
	default:
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}
}

func executorJobToolHandler(identity *centeridentity.Authenticator, st *centerstoreunix.Client) http.Handler {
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
		var q centerstore.JobOutputUpdate
		if err := servicehttp.Decode(r.Body, 192<<10, &q); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		q.ExecutorID = p.Node().ID
		q.JobID = r.PathValue("id")
		ctx := r.Context()
		action := r.PathValue("action")
		if action == "output" {
			result, err := st.PublishJobOutput(ctx, q)
			if err != nil {
				writeAgentToolError(w, err)
				return
			}
			chatWriteJSON(w, result)
			return
		}
		if action != "control" {
			http.NotFound(w, r)
			return
		}
		job, err := st.Job(ctx, q.JobID)
		if err != nil {
			writeAgentToolError(w, err)
			return
		}
		if job.Spec.ExecutorID != q.ExecutorID || job.DispatchID != q.DispatchID {
			http.NotFound(w, r)
			return
		}
		if job.State != centerstore.Accepted {
			writeAgentToolError(w, centerstore.ErrConflict)
			return
		}
		chatWriteJSON(w, map[string]bool{"cancel_requested": job.CancelRequested})
	})
}
