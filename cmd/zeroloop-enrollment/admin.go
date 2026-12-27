package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"html/template"
	"net/http"
	"slices"
	"time"

	"github.com/akzj/zeroloop/internal/centerenroll"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

var adminPage = template.Must(template.New("enrollment").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>ZeroLoop Enrollment</title></head><body>
<main><h1>Node enrollment</h1>
{{if .Message}}<p role="status">{{.Message}}</p>{{end}}
{{if .Invite.ID}}<dl><dt>Invitation ID</dt><dd><code>{{.Invite.ID}}</code></dd><dt>Token</dt><dd><code>{{.Invite.Token}}</code></dd></dl>{{end}}
{{if .JoinEnabled}}
<section><h2>Add Executor</h2>
<form method="post" action="/join/create"><label>Machine name <input name="name" pattern="[a-z][a-z0-9-]{0,62}" required></label> <button>Create install link</button></form>
<p>Run the command as a dedicated non-root user. <a href="/">Refresh pending machines</a> and compare the fingerprint with the terminal before verifying. This does not grant access to any user or Agent.</p>
{{range .Joins}}<article><h3>{{.Name}} · <code>{{.Node}}</code></h3>
{{if .Issued}}Verified · certificate issued. Check the connection on the Center Admin page.{{else}}
{{if .Command}}<pre>{{.Command}}</pre>{{end}}Expires {{.Expires}}
{{$id := .ID}}{{range .Fingerprints}}<form method="post" action="/join/approve"><input type="hidden" name="id" value="{{$id}}"><input type="hidden" name="fp" value="{{.}}"><code>{{.}}</code> <button>Verify this fingerprint</button></form>{{else}}<p>Waiting for machine</p>{{end}}
{{end}}</article>{{end}}</section>{{end}}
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

func adminRoutes(c config, web *centeroidc.Web, enrollment centerenroll.Service, revoke func(context.Context, storeprotocol.RevokeNodeRequest) error, auth *edgeauth.Authority, joins *joinService) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/auth/", web.Routes())
	for _, route := range []string{"GET /{$}", "POST /join/create", "POST /join/approve", "POST /invite", "POST /revoke", "POST /output-key"} {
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
				JoinEnabled bool
				Joins       []joinView
				Message     string
				Invite      centerenroll.Credentials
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
				case "/join/create", "/join/approve":
					if joins == nil {
						http.NotFound(w, r)
						return
					}
					if r.URL.Path == "/join/create" {
						_, err = joins.create(r.PostForm.Get("name"))
					} else {
						err = joins.approve(ctx, r.PostForm.Get("id"), r.PostForm.Get("fp"), actor.ID)
					}
					if err == nil {
						http.Redirect(w, r, "/", http.StatusSeeOther)
						return
					}
				case "/invite":
					expiry := time.Now().UTC().Add(5 * time.Minute)
					if role == "worker" {
						page.Invite, err = enrollment.InviteWorker(ctx, actor.ID, node, expiry)
					} else if role == "executor" {
						page.Invite, err = enrollment.Create(ctx, actor.ID, enrollmentprotocol.InvitationSpec{ExecutorID: node, Name: r.FormValue("name"), ExpiresAt: expiry})
					} else {
						err = edgeauth.ErrDenied
					}
				case "/revoke":
					err = revoke(ctx, storeprotocol.RevokeNodeRequest{Node: centeridentity.Node{Role: centeridentity.Role(role), ID: node}, Actor: actor.ID})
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
			if joins != nil {
				page.JoinEnabled = true
				page.Joins = joins.views()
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
