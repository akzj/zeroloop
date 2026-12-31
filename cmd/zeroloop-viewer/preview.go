package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"strings"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/keyservice"
)

type jobContentReader func(context.Context, centerpolicy.Subject, keyservice.Job) ([]byte, error)

type jobOutputReader func(context.Context, centerpolicy.Subject, keyservice.Job) (keyservice.OwnerOutput, error)

type previewContent struct {
	Available bool
	Text      string
}

const previewResizeScript = `(() => {
  let last = 0;
  const send = () => {
    if (!document.body) return;
    const height = Math.ceil(document.body.getBoundingClientRect().height + 1);
    if (height <= 0 || height === last) return;
    last = height;
    parent.postMessage({ type: "zeroloop-preview-height", height }, "*");
  };
  send();
  window.addEventListener("load", send);
  window.addEventListener("resize", send);
  if (window.ResizeObserver && document.body) new ResizeObserver(send).observe(document.body);
})()`

var previewScriptHash = func() string {
	sum := sha256.Sum256([]byte(previewResizeScript))
	return base64.StdEncoding.EncodeToString(sum[:])
}()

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
<section><h2>{{.OutputTitle}}</h2>
{{if .OutputMessage}}<p>{{.OutputMessage}}</p>{{end}}
{{if .Output.Available}}<pre>{{.Output.Text}}</pre>{{end}}
</section>
{{end}}
<script>` + previewResizeScript + `</script>
</body></html>`))

func previewJob(web *centeroidc.Web, input jobContentReader, output jobOutputReader, ancestors []string) http.Handler {
	policy := "default-src 'none'; script-src 'sha256-" + previewScriptHash + "'; style-src 'unsafe-inline'; base-uri 'none'; frame-ancestors " + strings.Join(ancestors, " ")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", policy)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		var page struct {
			LoginURL      string
			Denied        bool
			Input         previewContent
			Output        previewContent
			OutputTitle   string
			OutputMessage string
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
		job := keyservice.Job{
			Workspace: r.PathValue("workspace"), Agent: r.PathValue("agent"), ID: r.PathValue("job"),
		}
		in, inErr := input(r.Context(), user, job)
		out, outErr := output(r.Context(), user, job)
		if inErr != nil && outErr != nil {
			if (errors.Is(inErr, keyservice.ErrDenied) || errors.Is(inErr, keyservice.ErrMissing)) &&
				(errors.Is(outErr, keyservice.ErrDenied) || errors.Is(outErr, keyservice.ErrMissing)) {
				w.WriteHeader(http.StatusNotFound)
			} else {
				w.WriteHeader(http.StatusServiceUnavailable)
			}
			page.Denied = true
		}
		page.Input = previewContent{inErr == nil, string(in)}
		if inErr == nil && strings.HasPrefix(string(in), centerprotocol.FileJobPrefix) {
			if tool, req, err := centerprotocol.DecodeFileJob(string(in)); err == nil {
				pretty, _ := json.MarshalIndent(req, "", "  ")
				page.Input.Text = tool + "\n" + string(pretty)
			}
		}
		page.OutputTitle = "Output"
		switch {
		case outErr != nil:
			page.OutputMessage = "Output temporarily unavailable."
		case out.Kind == keyservice.OutputFinal:
			page.OutputTitle = "Final output"
			page.Output = previewContent{true, string(out.Data)}
		case out.Kind == keyservice.OutputSnapshot:
			page.OutputTitle = "Latest output snapshot"
			page.Output = previewContent{true, string(out.Data)}
			if out.State == centerprotocol.ResultUnknown {
				page.OutputMessage = "Result unknown. Showing the last output received."
			} else if out.State == centerprotocol.Finished {
				page.OutputMessage = "Final output unavailable. Showing the last output received."
			}
		case out.State == centerprotocol.Pending || out.State == centerprotocol.Claimed || out.State == centerprotocol.Accepted:
			page.OutputMessage = "No output received yet."
		case out.State == centerprotocol.ResultUnknown:
			page.OutputMessage = "Result unknown. No output snapshot was saved."
		default:
			page.OutputMessage = "No output available."
		}
		_ = previewPage.Execute(w, page)
	})
}
