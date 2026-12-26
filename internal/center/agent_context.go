package center

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"

	"github.com/akzj/zeroloop/internal/center/centerworker"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/protocol"
)

func workspaceContextHandler(web *centeroidc.Web, store *storeclient.Client, workers *centerworker.Hub) http.HandlerFunc {
	return func(out http.ResponseWriter, r *http.Request) {
		owner, ok := chatRequireUser(web, out, r)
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
		if err != nil || (status != "accepted" && status != "empty") {
			http.Error(w, "Context compaction unavailable. Check the Worker and Agent state.", 503)
			return
		}
		chatWriteJSON(w, map[string]string{"status": status})
	}
}
