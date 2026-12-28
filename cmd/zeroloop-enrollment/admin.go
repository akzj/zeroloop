package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"github.com/akzj/zeroloop/internal/centerenroll"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func adminRoutes(c config, web *centeroidc.Web, enrollment centerenroll.Service, revoke func(context.Context, storeprotocol.RevokeNodeRequest) error, auth *edgeauth.Authority, joins *joinService) http.Handler {
	mux := http.NewServeMux()
	if web != nil {
		mux.Handle("/auth/", web.Routes())
	}
	for _, route := range []string{"GET /{$}", "POST /join/create", "POST /join/approve", "POST /invite", "POST /revoke", "POST /output-key"} {
		mux.HandleFunc(route, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'self'; frame-ancestors 'none'")
			w.Header().Set("Referrer-Policy", "no-referrer")
			var actor centerpolicy.Subject
			var err error
			if web != nil {
				actor, err = web.User(r)
				if err != nil || (r.Method == http.MethodPost && r.Header.Get("Origin") != c.AdminOrigin) {
					http.Error(w, "denied", http.StatusForbidden)
					return
				}
			} else {
				// Only mounted on the separate, private Center admin socket. Never accept
				// an asserted subject on the HTTPS API or the node gateway.
				data, e := base64.RawURLEncoding.DecodeString(r.Header.Get("X-ZeroLoop-Actor"))
				if e != nil || json.Unmarshal(data, &actor) != nil {
					http.Error(w, "denied", http.StatusForbidden)
					return
				}
			}
			if actor.Issuer == "" || actor.ID == "" || !slices.Contains(c.Admins, actor) {
				http.Error(w, "denied", http.StatusForbidden)
				return
			}
			var page struct {
				Created     string `json:",omitempty"`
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
						page.Created, err = joins.create(r.PostForm.Get("name"))
					} else {
						err = joins.approve(ctx, r.PostForm.Get("id"), r.PostForm.Get("fp"), actor.ID)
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
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(page)
		})
	}
	return mux
}
