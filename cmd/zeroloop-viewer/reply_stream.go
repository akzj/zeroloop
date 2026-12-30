package main

import (
	"context"
	"net/http"
	"slices"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
)

type previewReader interface {
	ReadPreviewKey(context.Context, centerpolicy.Subject, centerprotocol.ImageScope) ([]byte, error)
}

// Only a short-lived draft key may reach the trusted UI. Committed message
// keys remain inside Viewer, even if a caller supplies a history ID here.
func previewKey(web imageSession, keys previewReader, origins []string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		w.Header().Set("Vary", "Origin")
		if origin == "" || !slices.Contains(origins, origin) || r.URL.RawQuery != "" {
			http.Error(w, "request denied", 403)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		scope := centerprotocol.ImageScope{ChatRef: centerprotocol.ChatRef{WorkspaceID: r.PathValue("workspace"), AgentID: r.PathValue("agent")}, ID: r.PathValue("attempt")}
		if !scope.Valid() {
			http.NotFound(w, r)
			return
		}
		user, err := web.User(r)
		if err != nil {
			http.Error(w, "authentication required", 401)
			return
		}
		key, err := keys.ReadPreviewKey(r.Context(), user, scope)
		if err != nil {
			viewerError(w, r, err)
			return
		}
		defer clear(key)
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write(key)
	}
}
