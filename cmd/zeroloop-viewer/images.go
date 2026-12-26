package main

import (
	"context"
	"encoding/json"
	"html/template"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/chatimages"
	"github.com/akzj/zeroloop/internal/keyservice"
	"github.com/akzj/zeroloop/internal/servicehttp"
)

type imageSession interface {
	User(*http.Request) (centerpolicy.Subject, error)
}
type imageKeys interface {
	CreateImageKey(context.Context, centerpolicy.Subject, keyservice.ImageRequest) (*keyservice.ImageGrant, error)
	OpenImageKey(context.Context, centerpolicy.Subject, centerprotocol.ImageScope) (*keyservice.ImageGrant, error)
}

// Upload grants and decrypted history have independent origin lists.
func imageCreate(web imageSession, keys imageKeys, origins []string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		w.Header().Set("Vary", "Origin")
		if origin == "" || !slices.Contains(origins, origin) || r.URL.RawQuery != "" {
			http.Error(w, "request denied", 403)
			return
		}
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		if r.Method == http.MethodOptions {
			w.Header().Set("Access-Control-Allow-Methods", "POST")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			w.WriteHeader(204)
			return
		}
		user, err := web.User(r)
		if err != nil {
			http.Error(w, "Sign in to Viewer first.", 401)
			return
		}
		var q keyservice.ImageRequest
		if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" || servicehttp.Decode(r.Body, 64<<10, &q) != nil || !q.Scope.Valid() || !centerprotocol.ValidContent(q.Format, q.Count, q.Text) {
			http.Error(w, "Invalid image request", 400)
			return
		}
		grant, err := keys.CreateImageKey(r.Context(), user, q)
		if err != nil {
			viewerError(w, r, err)
			return
		}
		defer clear(grant.Key)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(grant)
	}
}

var imagePage = template.Must(template.New("images").Parse(`<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width"><title>Encrypted message</title><style>body{font:16px system-ui;margin:.5rem;color-scheme:light dark;overflow-wrap:anywhere}img{max-width:100%;height:auto}figure{margin:1rem 0}p{white-space:pre-wrap}</style></head><body><p>{{.Text}}</p>{{range .Images}}<figure><img alt="Message attachment" src="{{.}}"></figure>{{end}}</body></html>`))

func imageHistory(web imageSession, keys imageKeys, root string, origins ...string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope := centerprotocol.ImageScope{ChatRef: centerprotocol.ChatRef{WorkspaceID: r.PathValue("workspace"), AgentID: r.PathValue("agent")}, ID: r.PathValue("message")}
		asJSON := r.URL.RawQuery == "format=json"
		if asJSON {
			origin := r.Header.Get("Origin")
			w.Header().Set("Vary", "Origin")
			if origin == "" || !slices.Contains(origins, origin) {
				http.Error(w, "request denied", http.StatusForbidden)
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Access-Control-Allow-Credentials", "true")
		}
		if !scope.Valid() || r.URL.RawQuery != "" && !asJSON || !filepath.IsAbs(root) {
			http.NotFound(w, r)
			return
		}
		user, err := web.User(r)
		if err != nil {
			if asJSON {
				http.Error(w, "Sign in to Viewer, then reload.", 401)
				return
			}
			setReturn(w, r.URL.EscapedPath(), 300)
			http.Redirect(w, r, "/auth/login", 303)
			return
		}
		grant, err := keys.OpenImageKey(r.Context(), user, scope)
		if err != nil {
			viewerError(w, r, err)
			return
		}
		defer clear(grant.Key)
		if !grant.Ref.Valid() {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(filepath.Join(root, grant.Ref.Digest))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer f.Close()
		blob, err := io.ReadAll(io.LimitReader(f, centerprotocol.MaxImageBundle+1))
		if err != nil {
			http.Error(w, "Image unavailable", 503)
			return
		}
		content, err := chatimages.Open(scope, grant.Ref, grant.Text, grant.Key, blob)
		if err != nil {
			http.Error(w, "Image unavailable", 503)
			return
		}
		if asJSON {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(struct {
				Text   string   `json:"text"`
				Images []string `json:"images"`
			}{content.Text, append([]string{}, content.URLs...)})
			return
		}
		// chatimages.Open constructs only PNG/JPEG data URLs from validated bytes.
		images := make([]template.URL, len(content.URLs))
		for i, url := range content.URLs {
			images[i] = template.URL(url)
		}
		w.Header().Set("Content-Security-Policy", "default-src 'none'; img-src data:; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'")
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = imagePage.Execute(w, struct {
			Text   string
			Images []template.URL
		}{content.Text, images})
	}
}
