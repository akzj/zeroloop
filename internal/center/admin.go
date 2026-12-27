package center

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func sessionHandler(web *centeroidc.Web, isAdmin func(centerpolicy.Subject) bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		identity, err := web.Identity(r)
		if err != nil {
			http.Error(w, "login required", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Zeroloop-Admin", strconv.FormatBool(isAdmin(identity.Subject)))
		_ = json.NewEncoder(w).Encode(identity)
	}
}

func adminExecutionPolicy(web *centeroidc.Web, store *storeclient.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, ok := chatSessionUser(web, w, r); !ok {
			return
		}
		values := r.URL.Query()
		query := storeprotocol.ExecutionPolicyRequest{
			WorkspaceID: values.Get("workspace_id"),
			AgentID:     values.Get("agent_id"),
			ExecutorID:  values.Get("executor_id"),
		}
		if issuer, id := values.Get("issuer"), values.Get("subject"); issuer != "" || id != "" {
			query.User = &centerpolicy.Subject{Issuer: issuer, ID: id}
		}
		if after := values.Get("after"); after != "" {
			var err error
			query.After, err = strconv.ParseUint(after, 10, 64)
			if err != nil {
				http.Error(w, "invalid policy cursor", http.StatusBadRequest)
				return
			}
		}
		policy, err := store.ExecutionPolicy(r.Context(), query)
		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		chatWriteJSON(w, policy)
	}
}

func adminWorkspaceHandoff(webOrigin string, store *storeclient.Client) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != webOrigin {
			http.Error(w, "invalid origin", http.StatusForbidden)
			return
		}
		var query centerprotocol.WorkspaceHandoff
		if err := servicehttp.Decode(r.Body, 4096, &query); err != nil {
			http.Error(w, "invalid workspace handoff", http.StatusBadRequest)
			return
		}
		err := store.HandoffWorkspace(r.Context(), query)
		if errors.Is(err, storeprotocol.ErrFenced) {
			http.Error(w, "workspace handoff denied", http.StatusConflict)
			return
		}
		if err != nil {
			chatWriteStoreErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}
}

func adminPolicyChange[Q any](web *centeroidc.Web, webOrigin string, change func(context.Context, Q) (uint64, error)) http.Handler {
	return http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		if _, ok := chatRequireUser(web, out, r); !ok {
			return
		}
		if origin := r.Header.Get("Origin"); origin != webOrigin {
			http.Error(out, "invalid origin", http.StatusForbidden)
			return
		}
		var body Q
		if servicehttp.Decode(r.Body, 8192, &body) != nil {
			http.Error(out, "invalid policy change", http.StatusBadRequest)
			return
		}
		rev, err := change(r.Context(), body)
		if errors.Is(err, storeprotocol.ErrFenced) {
			http.Error(out, "policy denied", http.StatusForbidden)
			return
		}
		if errors.Is(err, storeprotocol.ErrConflict) {
			http.Error(out, "rule already exists or has changed; refresh rules", http.StatusConflict)
			return
		}

		if err != nil {
			chatWriteStoreErr(out, err)
			return
		}
		chatWriteJSON(out, map[string]uint64{"revision": rev})
	})
}
