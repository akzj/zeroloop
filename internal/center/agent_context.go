package center

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"

	"github.com/akzj/zeroloop/internal/center/centerworker"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/pkg/rpc"
	"github.com/akzj/zeroloop/protocol"
)

func workspaceContextHandler(web *centeroidc.Web, store *storeclient.Client, workers *centerworker.Hub) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		owner, ok := chatSessionUser(web, out, r)
		if !ok {
			return
		}
		workspace := r.PathValue("ws")
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		route, err := store.ResolveWorkspaceContext(ctx, owner, workspace)
		if err != nil {
			chatWriteStoreErr(out, err)
			return
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(query) > 0 && (len(query) != 1 || len(query["agent"]) != 1 || !chatID.MatchString(query.Get("agent"))) {
			http.Error(out, "invalid agent", 400)
			return
		}
		if id := protocol.AgentID(query.Get("agent")); id != "" {
			if !slices.Contains(route.Inactive, id) && !slices.Contains(route.Agents, id) {
				http.NotFound(out, r)
				return
			}
			route.Agents = []protocol.AgentID{id}
		}
		result := make(map[protocol.AgentID]protocol.AgentContext)
		for agents := range slices.Chunk(route.Agents, centerprotocol.MaxContextAgents) {
			contexts, err := workers.ContextUsage(ctx, route.WorkerID, protocol.WorkspaceID(workspace), agents)
			if errors.Is(err, centerworker.ErrNoWorker) {
				break
			}
			if err != nil {
				http.Error(out, "Agent context unavailable", http.StatusServiceUnavailable)
				return
			}
			for _, sample := range contexts {
				if slices.Contains(agents, sample.AgentID) {
					result[sample.AgentID] = sample
				}
			}
		}
		ids := slices.Sorted(maps.Keys(result))
		items := make([]protocol.AgentContext, 0, len(ids))
		for _, id := range ids {
			items = append(items, result[id])
		}
		chatWriteJSON(out, items)
	}
}

func compactAgentHandler(web *centeroidc.Web, store *storeclient.Client, workers *centerworker.Hub, origin string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, ok := chatRequireUser(web, w, r)
		if !ok {
			return
		}
		if origin == "" || r.Header.Get("Origin") != origin || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "invalid command origin", 403)
			return
		}
		ws, agent := r.PathValue("ws"), protocol.AgentID(r.PathValue("agent"))
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		route, err := store.ResolveWorkspaceContext(ctx, owner, ws)
		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		if !slices.Contains(route.Agents, agent) {
			http.NotFound(w, r)
			return
		}
		status, err := workers.RequestCompact(ctx, route.WorkerID, protocol.AgentRef{WorkspaceID: protocol.WorkspaceID(ws), AgentID: agent})
		if errors.Is(err, rpc.ErrBusy) {
			http.Error(w, "Worker busy. Request was not queued.", http.StatusTooManyRequests)
			return
		}
		if err != nil || (status != "accepted" && status != "empty") {
			http.Error(w, "Context compaction unavailable. Check the Worker and Agent state.", 503)
			return
		}
		chatWriteJSON(w, map[string]string{"status": status})
	}
}

func agentControl(web *centeroidc.Web, store *storeclient.Client, workers *centerworker.Hub, origin, action string, batch bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, ok := chatRequireUser(web, w, r)
		if !ok {
			return
		}
		combined := action == "stop-and-cancel"
		if combined && !validJobCommand(w, r, origin) {
			return
		}
		if !combined && action != "status" && (origin == "" || r.Header.Get("Origin") != origin || r.Header.Get("Content-Type") != "application/json") {
			http.Error(w, "invalid command origin", 403)
			return
		}
		ws := r.PathValue("ws")
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		route, err := store.ResolveWorkspaceContext(ctx, owner, ws)
		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		ids := route.Agents
		// A new workspace is bound lazily on its first inbox delivery.
		if route.WorkerID == "" {
			agents, err := store.ListAgents(ctx, owner, ws)
			if err != nil {
				chatWriteStoreErr(w, err)
				return
			}
			for _, a := range agents {
				if a.Lifecycle == storeprotocol.ActiveAgent {
					ids = append(ids, protocol.AgentID(a.ID))
				}
			}
		}
		if !batch {
			id := protocol.AgentID(r.PathValue("agent"))
			if !slices.Contains(ids, id) {
				http.NotFound(w, r)
				return
			}
			ids = []protocol.AgentID{id}
		}
		w.Header().Set("Cache-Control", "no-store")
		command := action
		if action == "resume" && len(ids) == 1 && route.Versions[ids[0]] > 0 {
			command += ":" + strconv.FormatUint(route.Versions[ids[0]], 10)
		}
		if combined {
			command = "stop"
		}
		items := make([]protocol.AgentSnapshot, 0, len(ids))
		for part := range slices.Chunk(ids, centerprotocol.MaxContextAgents) {
			states, err := workers.Control(ctx, route.WorkerID, protocol.WorkspaceID(ws), part, command)
			if !batch && !combined && errors.Is(err, rpc.ErrBusy) {
				http.Error(w, "Worker busy. Request was not queued.", http.StatusTooManyRequests)
				return
			}
			for i, id := range part {
				ref := protocol.AgentRef{WorkspaceID: protocol.WorkspaceID(ws), AgentID: id}
				item := protocol.AgentSnapshot{AgentStateChange: protocol.AgentStateChange{AgentRef: ref, State: protocol.AgentUnknown}}
				if errors.Is(err, centerworker.ErrNoWorker) {
					item.State = protocol.AgentOffline
				} else if err == nil && i < len(states) && states[i].AgentRef == ref {
					item = states[i]
				}
				if !combined && action != "status" && (item.State == protocol.AgentOffline || item.State == protocol.AgentUnknown) {
					http.Error(w, "Worker unavailable. Check status before retrying.", 503)
					return
				}
				if version := route.Versions[id]; action == "resume" && version > 0 && item.State != protocol.AgentStopped {
					_, err := store.ChangeLifecycle(ctx, storeprotocol.LifecycleRequest{Owner: owner, ChatRef: storeprotocol.ChatRef{WorkspaceID: ws, AgentID: string(id)}, Expected: &version, ReleaseJobs: true})
					if err != nil {
						chatWriteStoreErr(w, err)
						return
					}
				}
				items = append(items, item)
			}
		}
		if combined {
			// Worker timeout must not consume the Store cancellation budget.
			ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 5*time.Second)
			defer cancel()
			scope := storeprotocol.JobScope{User: owner, WorkspaceID: ws, AgentID: string(ids[0])}
			summary, err := store.CancelActiveJobs(ctx, scope)
			if err == nil {
				// Recheck submissions that crossed the Worker stop acknowledgement.
				var latest storeprotocol.CancelSummary
				latest, err = store.CancelActiveJobs(ctx, scope)
				if err == nil {
					latest.Cancelled += summary.Cancelled
					summary = latest
				}
			}
			stopped := items[0].State == protocol.AgentStopped
			slog.Info("agent.stop_and_cancel", "stopped", stopped, "confirmed", err == nil, "cancelled", summary.Cancelled, "cancelling", summary.Cancelling, "unknown", summary.Unknown)
			chatWriteJSON(w, map[string]any{"stopped": stopped, "confirmed": err == nil, "jobs": summary})
		} else if batch {
			chatWriteJSON(w, items)
		} else {
			chatWriteJSON(w, items[0])
		}
	}
}
