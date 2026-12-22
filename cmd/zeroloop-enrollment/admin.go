package main

import (
	"encoding/base64"
	"encoding/json"
	"html/template"
	"net/http"
	"slices"
	"time"

	"github.com/akzj/zeroloop/internal/centerenroll"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/edgeauth"
)

var adminPage = template.Must(template.New("enrollment").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>ZeroLoop Enrollment</title></head><body>
<main><h1>Node enrollment</h1>
{{if .Message}}<p role="status">{{.Message}}</p>{{end}}
{{if .Invite.ID}}<dl><dt>Invitation ID</dt><dd><code>{{.Invite.ID}}</code></dd><dt>Token</dt><dd><code>{{.Invite.Token}}</code></dd></dl>{{end}}
<form method="post" action="/invite"><h2>Create invitation</h2>
<label>Role <select name="role"><option>executor</option><option>worker</option></select></label>
<label>Node ID <input name="node" required></label>
<label>Executor name <input name="name"></label><button>Create invitation</button></form>
<form method="post" action="/revoke"><h2>Revoke node</h2>
<label>Role <select name="role"><option>executor</option><option>worker</option></select></label>
<label>Node ID <input name="node" required></label><button>Revoke</button></form>
<form method="post" action="/output-key"><h2>Publish Key Service public key</h2>
<label>X25519 public key (base64) <input name="public_key" required></label><button>Publish key</button></form>
<form method="post" action="/auth/logout"><button>Sign out</button></form>
</main></body></html>`))

func adminRoutes(c config, web *centeroidc.Web, enrollment centerenroll.Service, store projectedStore, auth *edgeauth.Authority) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/auth/", web.Routes())
	for _, route := range []string{"GET /{$}", "POST /invite", "POST /revoke", "POST /output-key"} {
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'self'; frame-ancestors 'none'")
			w.Header().Set("Referrer-Policy", "no-referrer")
			actor, err := web.User(r)
			if err != nil && r.Method == http.MethodGet {
				http.Redirect(w, r, "/auth/login", http.StatusSeeOther)
				return
			}
			if err != nil || !slices.Contains(c.Admins, actor) || (r.Method == http.MethodPost && r.Header.Get("Origin") != c.AdminOrigin) {
				http.Error(w, "denied", http.StatusForbidden)
				return
			}
			var page struct {
				Message string
				Invite  centerenroll.Credentials
			}
			if r.Method == http.MethodPost {
				r.Body = http.MaxBytesReader(w, r.Body, 8192)
				if err := r.ParseForm(); err != nil {
					http.Error(w, "invalid form", http.StatusBadRequest)
					return
				}
				ctx := r.Context()
				role, node := r.FormValue("role"), r.FormValue("node")
				switch r.URL.Path {
				case "/invite":
					expiry := time.Now().UTC().Add(5 * time.Minute)
					if role == "worker" {
						page.Invite, err = enrollment.InviteWorker(ctx, actor.ID, node, expiry)
					} else if role == "executor" {
						page.Invite, err = enrollment.Create(ctx, actor.ID, centerstore.InvitationSpec{ExecutorID: node, Name: r.FormValue("name"), ExpiresAt: expiry})
					} else {
						err = edgeauth.ErrDenied
					}
				case "/revoke":
					if role == "worker" {
						_, err = store.RevokeWorker(ctx, node)
						if err == nil {
							_, err = store.projection.RevokeWorker(ctx, node)
						}
					} else if role == "executor" {
						_, err = store.RevokeExecutor(ctx, actor.ID, node)
						if err == nil {
							_, err = store.projection.RevokeExecutor(ctx, actor.ID, node)
						}
					} else {
						err = edgeauth.ErrDenied
					}
					page.Message = "Node revoked"
				case "/output-key":
					var raw []byte
					raw, err = base64.StdEncoding.DecodeString(r.FormValue("public_key"))
					if err == nil {
						err = auth.Publish(edgeauth.OutputSubject, edgeauth.Output, raw)
					}
					page.Message = "Key Service public key published"
				}
				if err != nil {
					http.Error(w, "operation rejected or unavailable", http.StatusBadRequest)
					return
				}
			}
			if r.Header.Get("Accept") == "application/json" {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(page)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_ = adminPage.Execute(w, page)
		})
	}
	return mux
}
