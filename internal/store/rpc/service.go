package rpc

import (
	"net/http"
	"strings"

	"github.com/akzj/zeroloop/internal/centerservicetls"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// ServiceHandler grants API operations to explicitly configured services.
// The legacy dispatch profile and the trusted Unix handler stay separate.
func ServiceHandler(local http.Handler, store storeprotocol.Dispatch, config centerservicetls.Config) http.Handler {
	dispatch := NetworkHandler(store, config.Peers)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer := centerservicetls.PeerID(r)
		id := config.Peers[peer]
		if id == "" {
			writeError(w, storeprotocol.ErrFenced)
			return
		}
		switch config.Roles[peer] {
		case "dispatch":
			dispatch.ServeHTTP(w, r)
		case "center":
			if centerOperation(r.URL.Path) {
				local.ServeHTTP(w, r)
				return
			}
			dispatch.ServeHTTP(w, r)
		case "key-service":
			if r.URL.Path == "/v1/job" || r.URL.Path == "/v1/get-sealed" || r.URL.Path == "/v1/workspace-access" {
				local.ServeHTTP(w, r)
				return
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}

func centerOperation(path string) bool {
	switch path {
	case "/v1/auth/flow-save", "/v1/auth/flow-consume", "/v1/auth/session-replace",
		"/v1/auth/session-current", "/v1/auth/session-revoke":
		return true
	}
	if !strings.HasPrefix(path, "/v1/") {
		return false
	}
	switch strings.TrimPrefix(path, "/v1/") {
	case "handoff-workspace", "apply-node-route", "lookup", "evaluate-execution", "worker-sign-key",
		"create-workspace", "list-workspaces", "create-agent", "list-agents", "append-message", "list-messages",
		"execution-policy", "change-policy-grant", "change-policy-delegation", "agent-executor-access", "set-agent-executor-access",
		"record-tool-call", "list-tool-calls", "get-envelope", "submit-sealed-job", "put-sealed", "get-sealed",
		"list-jobs-for-user", "jobs-for-agent", "executors-for-agent", "publish-job-output", "read-agent-job",
		"cancel-agent-job", "next-inbox", "acknowledge-inbox", "resolve-agent-scope", "resolve-workspace-context", "resolve-agent-owner":
		return true
	}
	return false
}
