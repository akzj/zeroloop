package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/keyservice"
)

type previewReader interface {
	ReadPreview(context.Context, centerpolicy.Subject, centerprotocol.ChatRef, keyservice.PreviewCursor) (*keyservice.ReplyPreview, error)
}

// The browser can resume from the last complete SSE event it applied.
func replyStream(web imageSession, keys previewReader, origins []string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		w.Header().Set("Vary", "Origin")
		if origin == "" || !slices.Contains(origins, origin) {
			http.Error(w, "request denied", 403)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		ref := centerprotocol.ChatRef{WorkspaceID: r.PathValue("workspace"), AgentID: r.PathValue("agent")}
		if !(centerprotocol.ImageScope{ChatRef: ref, ID: "preview"}).Valid() {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("X-Accel-Buffering", "no")
		rc := http.NewResponseController(w)
		var cursor keyservice.PreviewCursor
		if r.URL.RawQuery != "" {
			q, err := url.ParseQuery(r.URL.RawQuery)
			offset, parseErr := strconv.Atoi(q.Get("offset"))
			cursor = keyservice.PreviewCursor{Attempt: q.Get("attempt"), Offset: offset}
			if err != nil || parseErr != nil || len(q) != 2 || len(q["attempt"]) != 1 || len(q["offset"]) != 1 || !cursor.Valid() {
				http.Error(w, "invalid preview cursor", 400)
				return
			}
		}
		var sent time.Time
		for {
			user, err := web.User(r)
			if err != nil {
				if sent.IsZero() {
					http.Error(w, "authentication required", 401)
				}
				return
			}
			p, err := keys.ReadPreview(r.Context(), user, ref, cursor)
			if err != nil {
				if sent.IsZero() {
					viewerError(w, r, err)
				}
				return
			}
			if p == nil {
				p = &keyservice.ReplyPreview{Clear: true}
			}
			if sent.IsZero() {
				w.Header().Set("Content-Type", "text/event-stream")
			}
			if p.Delta != "" || p.Attempt != cursor.Attempt || time.Since(sent) > 8*time.Second {
				raw, _ := json.Marshal(p)
				_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if _, err = fmt.Fprintf(w, "data: %s\n\n", raw); err != nil || rc.Flush() != nil {
					return
				}
				_ = rc.SetWriteDeadline(time.Time{})
				cursor = p.PreviewCursor
				cursor.Offset += len(p.Delta)
				sent = time.Now()
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(350 * time.Millisecond):
			}
		}
	}
}
