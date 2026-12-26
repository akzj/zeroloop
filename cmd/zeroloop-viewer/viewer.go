package main

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strings"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/keyservice"
)

const returnCookie = "__Host-zl-viewer-return"

var page = template.Must(template.New("viewer").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Zeroloop Viewer</title></head>
<body><main><h1>Zeroloop Viewer</h1>{{if .Enabled}}<h2>Log access requests</h2>
{{range .Tickets}}<article><h3>{{.Job.Workspace}} / {{.Job.Agent}} / {{.Job.ID}}</h3>
<dl><dt>Executor</dt><dd>{{.Job.Executor}}</dd><dt>Purpose</dt><dd>{{.Purpose}}</dd>
<dt>Object version</dt><dd><code>{{.ObjectVersion}}</code></dd>
<dt>Recipient fingerprint</dt><dd><code>{{.Fingerprint}}</code></dd>
<dt>Expires</dt><dd>{{.ExpiresAt}}</dd></dl>
<form method="post" action="/approvals"><input type="hidden" name="ticket" value="{{.ID}}">
<button name="decision" value="approve">Approve</button>
<button name="decision" value="reject">Reject</button></form></article>
{{else}}<p>No pending requests.</p>{{end}}{{end}}
</main></body></html>`))

func viewerHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
		next.ServeHTTP(w, r)
	})
}

func mountViewer(mux *http.ServeMux, web *centeroidc.Web, client *keyservice.Client, origin string) {
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		user, err := web.User(r)
		if err != nil {
			http.Redirect(w, r, "/auth/login", http.StatusSeeOther)
			return
		}
		if cookie, err := r.Cookie(returnCookie); err == nil {
			setReturn(w, "", -1)
			if dest, err := url.ParseRequestURI(cookie.Value); err == nil && (strings.HasPrefix(dest.Path, "/jobs/") || strings.HasPrefix(dest.Path, "/preview/jobs/") || strings.HasPrefix(dest.Path, "/images/")) &&
				dest.Host == "" && dest.RawQuery == "" && !strings.ContainsAny(dest.Path, "\\\r\n") {
				http.Redirect(w, r, dest.EscapedPath(), http.StatusSeeOther)
				return
			}
		}
		var tickets []keyservice.Ticket
		if client != nil {
			tickets, err = client.Pending(r.Context(), user)
			if err != nil {
				http.Error(w, "Key Service unavailable", http.StatusServiceUnavailable)
				return
			}
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_ = page.Execute(w, struct {
			Enabled bool
			Tickets []keyservice.Ticket
		}{client != nil, tickets})
	})
	if client == nil {
		return
	}
	mux.Handle("GET /jobs/{workspace}/{agent}/{job}", viewJobContent(web, client.Read))
	mux.Handle("GET /jobs/{workspace}/{agent}/{job}/input", viewJobContent(web, client.ReadInput))
	mux.HandleFunc("POST /approvals", func(w http.ResponseWriter, r *http.Request) {
		user, err := web.User(r)
		if err != nil || r.Header.Get("Origin") != origin {
			http.Error(w, "request denied", http.StatusForbidden)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 4096)
		if err := r.ParseForm(); err != nil || len(r.PostForm["ticket"]) != 1 || len(r.PostForm["decision"]) != 1 {
			http.Error(w, "invalid decision", http.StatusBadRequest)
			return
		}
		decision := r.PostForm.Get("decision")
		if decision != "approve" && decision != "reject" {
			http.Error(w, "invalid decision", http.StatusBadRequest)
			return
		}
		if err := client.Decide(r.Context(), user, r.PostForm.Get("ticket"), decision == "approve"); err != nil {
			viewerError(w, r, err)
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther)
	})
}

func viewJobContent(web *centeroidc.Web, read func(context.Context, centerpolicy.Subject, keyservice.Job) ([]byte, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, err := web.User(r)
		if err != nil {
			if dest := r.URL.EscapedPath(); len(dest) < 1024 {
				setReturn(w, dest, 300)
			}
			http.Redirect(w, r, "/auth/login", http.StatusSeeOther)
			return
		}
		plain, err := read(r.Context(), user, keyservice.Job{
			Workspace: r.PathValue("workspace"), Agent: r.PathValue("agent"), ID: r.PathValue("job"),
		})
		if err != nil {
			viewerError(w, r, err)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = w.Write(plain)
	})
}

func setReturn(w http.ResponseWriter, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{Name: returnCookie, Value: value, MaxAge: maxAge, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

func viewerError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, keyservice.ErrDenied) || errors.Is(err, keyservice.ErrMissing) {
		http.NotFound(w, r)
		return
	}
	http.Error(w, "Key Service unavailable", http.StatusServiceUnavailable)
}
