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
	"github.com/akzj/zeroloop/internal/centerstoreunix"
	"github.com/akzj/zeroloop/protocol"
)

func workspaceContextHandler(web *centeroidc.Web, store *centerstoreunix.Client, workers *centerworker.Hub) http.HandlerFunc {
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
