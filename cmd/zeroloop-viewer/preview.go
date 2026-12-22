package main

import (
	"context"
	"errors"
	"html/template"
	"net/http"
	"strings"

	"github.com/akzj/zeroloop/internal/centerkeysvc"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
)

type jobContentReader func(context.Context, centerpolicy.Subject, centerkeysvc.Job) ([]byte, error)

type previewContent struct {
	Available bool
	Text      string
}

var previewPage = template.Must(template.New("preview").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>Tool input and output</title>
<style>
html {color-scheme:dark}
body {margin:0;padding:10px 12px;background:#1d1d22;color:#e7e7ed;font:13px system-ui,sans-serif}
h2 {font-size:12px;color:#a9bcfb;margin:0 0 6px}
section + section {margin-top:12px}
pre {margin:0;padding:8px;border:1px solid #383841;border-radius:5px;background:#242429;white-space:pre-wrap;overflow-wrap:anywhere;font:12px/1.5 ui-monospace,monospace;user-select:text}
p {margin:0;color:#babac7}
a {color:#bccbff}
</style></head><body>
{{if .LoginURL}}
<p><a href="{{.LoginURL}}" target="_blank" rel="noopener noreferrer">Open in Viewer</a> to sign in or when embedded sessions are blocked.</p>
{{else if .Denied}}<p>Tool content unavailable.</p>
{{else}}
<section><h2>Input</h2>{{if .Input.Available}}<pre>{{.Input.Text}}</pre>{{else}}<p>Input unavailable.</p>{{end}}</section>
<section><h2>Final output</h2>{{if .Output.Available}}<pre>{{.Output.Text}}</pre>{{else}}<p>Final output unavailable.</p>{{end}}</section>
{{end}}
</body></html>`))

func previewJob(web *centeroidc.Web, input, output jobContentReader, ancestors []string) http.Handler {
	policy := "default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; frame-ancestors " + strings.Join(ancestors, " ")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", policy)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		var page struct {
			LoginURL string
			Denied   bool
			Input    previewContent
			Output   previewContent
		}
		user, err := web.User(r)
		if err != nil {
			// Login runs in a top-level Viewer tab, never in the embedded frame.
			path := r.URL.EscapedPath()
			if r.Header.Get("Sec-Fetch-Dest") == "document" && len(path) < 1024 {
				setReturn(w, path, 300)
				http.Redirect(w, r, "/auth/login", http.StatusSeeOther)
				return
			}
			page.LoginURL = path
			_ = previewPage.Execute(w, page)
			return
		}
		job := centerkeysvc.Job{
			Workspace: r.PathValue("workspace"), Agent: r.PathValue("agent"), ID: r.PathValue("job"),
		}
		in, inErr := input(r.Context(), user, job)
		out, outErr := output(r.Context(), user, job)
		if inErr != nil && outErr != nil {
			if (errors.Is(inErr, centerkeysvc.ErrDenied) || errors.Is(inErr, centerkeysvc.ErrMissing)) &&
				(errors.Is(outErr, centerkeysvc.ErrDenied) || errors.Is(outErr, centerkeysvc.ErrMissing)) {
				w.WriteHeader(http.StatusNotFound)
			} else {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
			page.Denied = true
		}
		page.Input = previewContent{inErr == nil, string(in)}
		page.Output = previewContent{outErr == nil, string(out)}
		_ = previewPage.Execute(w, page)
	})
}
