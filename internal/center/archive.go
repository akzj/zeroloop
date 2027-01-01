package center

import (
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/internal/storeclient"
	sp "github.com/akzj/zeroloop/internal/storeprotocol"
)

func archiveList(web *centeroidc.Web, st *storeclient.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, ok := chatSessionUser(web, w, r)
		if !ok {
			return
		}
		v, err := url.ParseQuery(r.URL.RawQuery)
		q := sp.ArchiveQuery{Owner: owner, Workspace: v.Get("workspace_id"), Search: v.Get("q"), Limit: 25}
		for key, values := range v {
			if err != nil || len(values) != 1 {
				http.Error(w, "invalid query", 400)
				return
			}
			switch key {
			case "limit":
				q.Limit, err = strconv.Atoi(values[0])
			case "offset":
				q.Offset, err = strconv.Atoi(values[0])
			case "q", "workspace_id":
			default:
				http.Error(w, "invalid filter", 400)
				return
			}
		}
		if err != nil || q.Limit < 1 || q.Limit > 64 || q.Offset < 0 || len(q.Search) > 256 || q.Workspace != "" && !chatID.MatchString(q.Workspace) {
			http.Error(w, "invalid query", 400)
			return
		}
		page, err := st.ArchivedAgents(r.Context(), q)
		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		chatWriteJSON(w, page)
	}
}

type archiveVersion struct {
	Expected *uint64 `json:"lifecycle_version"`
}
type archiveItem struct {
	sp.ChatRef
	archiveVersion
}
type archiveResult struct {
	sp.ChatRef
	Agent *sp.Agent `json:"agent,omitempty"`
	Error string    `json:"error,omitempty"`
}

func archiveCommand(web *centeroidc.Web, st *storeclient.Client, b *agentStateBroker, origin string, archive, batch bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		owner, ok := chatRequireUser(web, w, r)
		if !ok {
			return
		}
		if origin == "" || r.Header.Get("Origin") != origin || r.Header.Get("Content-Type") != "application/json" {
			http.Error(w, "invalid command origin", 403)
			return
		}
		var body struct {
			Items []archiveItem `json:"items"`
		}
		if batch {
			if servicehttp.Decode(r.Body, 32768, &body) != nil || len(body.Items) < 1 || len(body.Items) > 64 {
				http.Error(w, "expected 1–64 agents", 400)
				return
			}
		} else {
			var version *archiveVersion
			if servicehttp.Decode(r.Body, 1024, &version) != nil || version == nil {
				http.Error(w, "invalid version", 400)
				return
			}
			body.Items = []archiveItem{{sp.ChatRef{WorkspaceID: r.PathValue("ws"), AgentID: r.PathValue("agent")}, *version}}
		}
		seen := map[sp.ChatRef]bool{}
		for _, item := range body.Items {
			if seen[item.ChatRef] || !chatID.MatchString(item.WorkspaceID) || !chatID.MatchString(item.AgentID) {
				http.Error(w, "invalid or duplicate agent", 400)
				return
			}
			seen[item.ChatRef] = true
		}
		results := make([]archiveResult, 0, len(body.Items))
		for _, item := range body.Items {
			a, err := st.ChangeLifecycle(r.Context(), sp.LifecycleRequest{Owner: owner, ChatRef: item.ChatRef, Archive: archive, Expected: item.Expected})
			if err == nil {
				b.catalog(owner, item.WorkspaceID)
			}
			if !batch {
				if err != nil {
					chatWriteStoreErr(w, err)
					return
				}
				if a.Lifecycle == sp.Archiving || a.Lifecycle == sp.Restoring {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusAccepted)
				}
				chatWriteJSON(w, a)
				return
			}
			result := archiveResult{ChatRef: item.ChatRef}
			switch {
			case err == nil:
				result.Agent = &a
			case errors.Is(err, sp.ErrNotFound):
				result.Error = "not_found"
			case errors.Is(err, sp.ErrConflict):
				result.Error = "conflict"
			default:
				result.Error = "unavailable"
			}
			results = append(results, result)
		}
		chatWriteJSON(w, results)
	}
}
