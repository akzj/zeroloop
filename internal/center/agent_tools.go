package center

import (
	"errors"
	"net/http"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func agentToolsHandler(identity *centeridentity.Authenticator, st *storeclient.Client, hub *eventHub) http.Handler {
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
			centerprotocol.JobWait
			storeprotocol.ChatRef
			ExecutorID string `json:"executor_id"`
			Cursor     string `json:"cursor"`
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
		origin := storeprotocol.ChatOrigin{ChatRef: q.ChatRef, WorkerID: p.Node().ID, EventID: r.Header.Get("X-Zeroloop-Source-Event")}
		scope, err := st.ResolveAgentScope(ctx, origin)
		if err != nil {
			writeAgentToolError(w, err)
			return
		}
		scope.ExecutorID = q.ExecutorID
		var result any
		switch r.PathValue("action") {
		case centerprotocol.ToolJobs:
			result, err = st.JobsForAgent(ctx, storeprotocol.AgentJobsRequest{Scope: scope, After: q.Cursor})
		case centerprotocol.ToolListExecutors:
			result, err = st.ExecutorsForAgent(ctx, scope)
		case centerprotocol.ToolCancelJob:
			result, err = st.CancelAgentJob(ctx, scope, q.JobID)
		case centerprotocol.ToolReadJob:
			if q.WaitMS < 0 || q.WaitMS > centerprotocol.MaxJobWaitMS {
				err = storeprotocol.ErrInvalid
				break
			}
			var wake <-chan struct{}
			if q.WaitMS > 0 {
				// Subscribe before reading to close the gap between snapshot and wait.
				ch, stop := hub.subscribeID(hub.jobReaders, q.JobID)
				defer stop()
				wake = ch
			}
			read, readErr := st.ReadAgentJob(ctx, storeprotocol.JobReadRequest{Scope: scope, ID: q.JobID})
			result, err = read, readErr
			if err != nil || !q.Unchanged(read.Job) {
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-time.After(time.Duration(q.WaitMS) * time.Millisecond):
			}
			if identity.Recheck(ctx, p) != nil {
				http.Error(w, "node not admitted", http.StatusForbidden)
				return
			}
			scope, err = st.ResolveAgentScope(ctx, origin)
			if err == nil {
				scope.ExecutorID = q.ExecutorID
				result, err = st.ReadAgentJob(ctx, storeprotocol.JobReadRequest{Scope: scope, ID: q.JobID})
			}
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

func recordToolCallHandler(identity *centeridentity.Authenticator, st *storeclient.Client) http.Handler {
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
			storeprotocol.ChatRef
			storeprotocol.ToolCallUpdate
		}
		if err := servicehttp.Decode(r.Body, 4<<10, &q); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		origin := storeprotocol.ChatOrigin{ChatRef: q.ChatRef, WorkerID: p.Node().ID, EventID: r.Header.Get("X-Zeroloop-Source-Event")}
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
	case errors.Is(err, storeprotocol.ErrNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, storeprotocol.ErrInvalid):
		http.Error(w, "invalid request", http.StatusBadRequest)
	case errors.Is(err, storeprotocol.ErrConflict), errors.Is(err, storeprotocol.ErrFenced):
		http.Error(w, "request denied", http.StatusConflict)
	default:
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}
}

func executorJobOutputHandler(identity *centeridentity.Authenticator, st *storeclient.Client) http.Handler {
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
