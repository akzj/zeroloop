package center

import (
	"errors"
	"net/http"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func agentExecutorAccessHandler(web *centeroidc.Web, st *storeclient.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := chatRequireUser(web, w, r)
		if !ok {
			return
		}
		ref := storeprotocol.ChatRef{WorkspaceID: r.PathValue("ws"), AgentID: r.PathValue("agent")}
		access, err := st.AgentExecutorAccess(r.Context(), storeprotocol.AgentExecutorAccessRequest{Owner: user, ChatRef: ref})
		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		chatWriteJSON(w, access)
	}
}

func changeAgentExecutorAccessHandler(web *centeroidc.Web, st *storeclient.Client, webOrigin string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := chatRequireUser(web, w, r)
		if !ok {
			return
		}
		if webOrigin == "" || r.Header.Get("Origin") != webOrigin {
			http.Error(w, "invalid origin", http.StatusForbidden)
			return
		}
		var body struct {
			DurationMinutes int    `json:"duration_minutes"`
			RevokeAll       bool   `json:"revoke_all"`
			Expected        uint64 `json:"expected"`
			ExecutorID      string `json:"executor_id"`
			Operation       string `json:"operation"`
			Enabled         *bool  `json:"enabled"`
		}
		if servicehttp.Decode(r.Body, 2048, &body) != nil || body.Enabled == nil || body.Expected == 0 ||
			!chatID.MatchString(body.ExecutorID) || !chatID.MatchString(body.Operation) {
			http.Error(w, "invalid executor permission", http.StatusBadRequest)
			return
		}
		ref := storeprotocol.ChatRef{WorkspaceID: r.PathValue("ws"), AgentID: r.PathValue("agent")}
		access, err := st.SetAgentExecutorAccess(r.Context(), storeprotocol.AgentExecutorAccessUpdate{
			AgentExecutorAccessRequest: storeprotocol.AgentExecutorAccessRequest{Owner: user, ChatRef: ref},
			DurationMinutes:            body.DurationMinutes, RevokeAll: body.RevokeAll, Expected: body.Expected, ExecutorID: body.ExecutorID, Operation: body.Operation, Enabled: *body.Enabled,
		})
		if errors.Is(err, storeprotocol.ErrFenced) {
			http.Error(w, "executor permission is no longer available", http.StatusForbidden)
			return
		}
		if errors.Is(err, storeprotocol.ErrConflict) {
			http.Error(w, "executor authorization changed; refresh permissions", http.StatusConflict)
			return
		}

		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		chatWriteJSON(w, access)
	}
}
