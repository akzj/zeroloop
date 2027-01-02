package center

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/center/centerworker"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func agentToolsHandler(identity *centeridentity.Authenticator, st *storeclient.Client, hub *eventHub, broker *agentStateBroker, workers *centerworker.Hub) http.Handler {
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
			Ref    *centerprotocol.ImageRef `json:"ref,omitempty"`
			Sealed []byte                   `json:"sealed,omitempty"`
			storeprotocol.ChatRef
			ExecutorID string `json:"executor_id"`
			Cursor     string `json:"cursor"`
			JobID      string `json:"job_id"`
			Recipient  string `json:"id"`
			Message    string `json:"message"`
			DeliveryID string `json:"delivery_id"`
		}
		limit := int64(80 << 10)
		if r.PathValue("action") == centerprotocol.ToolSendTo {
			limit = centerprotocol.MaxMessageRequest
		}
		if err := servicehttp.Decode(r.Body, limit, &q); err != nil {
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
			waitStart := time.Now()
			select {
			case <-ctx.Done():
				return
			case <-wake:
			case <-time.After(time.Duration(q.WaitMS) * time.Millisecond):
			}
			w.Header().Set(centerprotocol.TraceWait, strconv.FormatInt(int64(time.Since(waitStart)), 10))
			if identity.Recheck(ctx, p) != nil {
				http.Error(w, "node not admitted", http.StatusForbidden)
				return
			}
			scope, err = st.ResolveAgentScope(ctx, origin)
			if err == nil {
				scope.ExecutorID = q.ExecutorID
				result, err = st.ReadAgentJob(ctx, storeprotocol.JobReadRequest{Scope: scope, ID: q.JobID})
			}
		case centerprotocol.ToolSpawnAgent:
			var a storeprotocol.Agent
			a, err = st.CreateAgentWithProfile(ctx, storeprotocol.ChatAgentCreateRequest{Owner: scope.User, WorkspaceID: scope.WorkspaceID, Name: q.Recipient, Spawn: &storeprotocol.SpawnRequest{Origin: origin, DeliveryID: q.DeliveryID, Task: q.Message}})
			if err == nil {
				broker.catalog(scope.User, scope.WorkspaceID)
				result = a
			}
		case centerprotocol.ToolListAgents:
			result, err = listTeam(ctx, st, scope, workers, origin.WorkerID)
		case centerprotocol.ToolReport:
			result, err = reportTask(ctx, st, scope, origin.EventID, q.Message, q.DeliveryID)
		case centerprotocol.ToolSendTo:
			if q.Recipient == "parent" {
				// ResolveAgentScope validates both direct and delegated origins.
				// Store rechecks authorization on append.
				if q.Ref != nil || len(q.Sealed) != 0 || q.DeliveryID == "" || len(q.DeliveryID) > 512 || strings.TrimSpace(q.Message) == "" || len(q.Message) > 8192 {
					err = storeprotocol.ErrInvalid
					break
				}
				result, err = deliverParent(ctx, st, scope, q.Message, q.DeliveryID, "update:")
				break
			}
			result, err = sendAgentMessage(ctx, st, scope, q.Recipient, q.Message, q.DeliveryID, q.Ref, q.Sealed)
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
