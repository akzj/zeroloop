package rpc

import (
	"context"
	"net/http"
	"strings"

	"github.com/akzj/zeroloop/internal/centerservicetls"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

// ServiceHandler grants API operations to explicitly configured services.
// The legacy dispatch profile and the trusted Unix handler stay separate.
func ServiceHandler(local http.Handler, store storeprotocol.Dispatch, config centerservicetls.Config) http.Handler {
	dispatch := NetworkHandler(store, config.Peers)
	var enrollment http.Handler
	if authority, ok := store.(storeprotocol.NodeAuthority); ok {
		enrollment = EnrollmentHandler(authority)
	}
	directories := make(map[string]http.Handler)
	if directory, ok := store.(workerDirectory); ok {
		for peer, id := range config.Peers {
			if config.Roles[peer] == "worker" {
				directories[peer] = workerDirectoryHandler(id, directory)
			}
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		peer := centerservicetls.PeerID(r)
		id := config.Peers[peer]
		if id == "" {
			writeError(w, storeprotocol.ErrFenced)
			return
		}
		switch config.Roles[peer] {
		case "dispatch":
			if r.URL.Path == "/v1/prepare-dispatch" {
				http.NotFound(w, r)
				return
			}
			dispatch.ServeHTTP(w, r)
		case "center":
			if centerOperation(r.URL.Path) {
				if r.URL.Path == "/v1/list-ready-executors" {
					r = r.WithContext(context.WithValue(r.Context(), callerKey{}, id))
				}
				local.ServeHTTP(w, r)
				return
			}
			dispatch.ServeHTTP(w, r)
		case "key-service":
			if keyServiceOperation(r.URL.Path) {
				local.ServeHTTP(w, r)
				return
			}
			http.NotFound(w, r)
		case "enrollment":
			if enrollment != nil {
				enrollment.ServeHTTP(w, r)
				return
			}
			http.NotFound(w, r)
		case "worker":
			if directory := directories[peer]; directory != nil {
				directory.ServeHTTP(w, r)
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
	case "event-stats", "node-bindings", "events", "list-ready-executors", "handoff-workspace", "node-binding", "lookup", "evaluate-execution", "worker-sign-key",
		"create-workspace", "list-workspaces", "create-agent", "list-agents", "append-message", "list-messages", "message-page", "read-agent-events",
		"execution-policy", "change-policy-grant", "change-policy-delegation", "agent-executor-access", "set-agent-executor-access",
		"record-tool-call", "list-tool-calls", "submit-sealed-job", "put-sealed", "get-sealed",
		"list-jobs-for-user", "jobs-for-agent", "executors-for-agent", "publish-job-output", "read-agent-job",
		"cancel-agent-job", "next-inbox", "acknowledge-inbox", "resolve-agent-scope", "resolve-workspace-context", "resolve-agent-owner":
		return true
	}
	return false
}

// RuntimeHandler limits the Unix socket shared by the local Center and Key
// Service to their runtime APIs. Enrollment writes use its own listener.
func RuntimeHandler(local http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if centerOperation(r.URL.Path) || keyServiceOperation(r.URL.Path) {
			local.ServeHTTP(w, r)
			return
		}
		switch r.URL.Path {
		case "/v1/attach", "/v1/detach", "/v1/expire",
			"/v1/prepare-dispatch", "/v1/acknowledge", "/v1/mark-unknown", "/v1/finish":
			local.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}

func keyServiceOperation(path string) bool {
	switch path {
	case "/v1/job", "/v1/get-sealed", "/v1/workspace-access", "/v1/node-binding", "/v1/read-agent-job":
		return true
	default:
		return false
	}
}
