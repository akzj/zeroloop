package main

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/keyservice"
)

type previewLogin struct{ centeroidc.LoginFlow }

func TestJobPreviewUsesViewerSessionAndEscapesContent(t *testing.T) {
	origin := "https://viewer.example.test"
	const parent = "https://center.example.test"
	const path = "/preview/jobs/ws/agent/job"
	user := centerpolicy.Subject{Issuer: "https://idp.example.test", ID: "owner"}
	sessions := new(centeroidc.MemorySessions)
	token := strings.Repeat("a", 43)
	if err := sessions.Replace(t.Context(), [32]byte{}, sha256.Sum256([]byte(token)),
		centeroidc.Session{Subject: user, ExpiresAt: time.Now().Add(time.Minute)}); err != nil {
		t.Fatal(err)
	}
	web, err := centeroidc.NewWeb(previewLogin{}, sessions, origin, http.SameSiteNoneMode)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	output := keyservice.OwnerOutput{Kind: keyservice.OutputSnapshot, State: centerprotocol.ResultUnknown}
	var outputErr error
	reader := func(_ context.Context, principal centerpolicy.Subject, job keyservice.Job) ([]byte, error) {
		calls++
		if principal != user || job.ID != "job" || job.Workspace != "ws" || job.Agent != "agent" {
			t.Fatalf("unexpected content scope: %+v %+v", principal, job)
		}
		return []byte("<b>original content</b>"), nil
	}
	mux := http.NewServeMux()
	mux.Handle("GET /preview/jobs/{workspace}/{agent}/{job}", previewJob(web, reader, func(ctx context.Context, user centerpolicy.Subject, job keyservice.Job) (keyservice.OwnerOutput, error) {
		data, err := reader(ctx, user, job)
		if err != nil {
			return keyservice.OwnerOutput{}, err
		}
		result := output
		if result.Kind != keyservice.OutputNone {
			result.Data = data
		}
		return result, outputErr
	}, []string{parent}))
	mux.HandleFunc("GET /approvals", func(http.ResponseWriter, *http.Request) {})
	handler := viewerHeaders(mux)

	request := httptest.NewRequest(http.MethodGet, origin+path, nil)
	request.Header.Set("Sec-Fetch-Dest", "iframe")
	anonymous := httptest.NewRecorder()
	handler.ServeHTTP(anonymous, request)
	if calls != 0 || !strings.Contains(anonymous.Body.String(), "Open in Viewer") || anonymous.Header().Get("Location") != "" {
		t.Fatalf("anonymous iframe initiated login or accessed content: %s", anonymous.Body.String())
	}
	request.AddCookie(&http.Cookie{Name: "__Host-zl-session", Value: token})
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || calls != 2 ||
		strings.Count(response.Body.String(), "&lt;b&gt;original content&lt;/b&gt;") != 2 ||
		strings.Contains(response.Body.String(), "<b>original content</b>") ||
		!strings.Contains(response.Body.String(), "Result unknown. Showing the last output received.") {
		t.Fatalf("incorrect frame content: %s", response.Body.String())
	}
	body := response.Body.String()
	start := strings.Index(body, "<script>")
	if start < 0 {
		t.Fatal("missing preview resize script")
	}
	rest := body[start+len("<script>"):]
	end := strings.Index(rest, "</script>")
	if end < 0 {
		t.Fatal("unterminated preview resize script")
	}
	sum := sha256.Sum256([]byte(rest[:end]))
	if !strings.Contains(rest[:end], "zeroloop-preview-height") ||
		!strings.Contains(response.Header().Get("Content-Security-Policy"), "script-src 'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+"'") {
		t.Fatal("preview script blocked by CSP")
	}
	if got := response.Header().Get("Content-Security-Policy"); !strings.HasSuffix(got, "frame-ancestors "+parent) {
		t.Fatalf("incorrect frame scope: %s", got)
	}
	output = keyservice.OwnerOutput{Kind: keyservice.OutputNone, State: centerprotocol.Accepted}
	noOutput := httptest.NewRecorder()
	handler.ServeHTTP(noOutput, request)
	if noOutput.Code != http.StatusOK || !strings.Contains(noOutput.Body.String(), "No output received yet.") {
		t.Fatalf("incorrect empty output: %s", noOutput.Body.String())
	}
	outputErr = keyservice.ErrUnavailable
	unavailable := httptest.NewRecorder()
	handler.ServeHTTP(unavailable, request)
	if unavailable.Code != http.StatusOK || !strings.Contains(unavailable.Body.String(), "Output temporarily unavailable.") {
		t.Fatalf("incorrect output error: %s", unavailable.Body.String())
	}
	approvals := httptest.NewRecorder()
	handler.ServeHTTP(approvals, httptest.NewRequest(http.MethodGet, origin+"/approvals", nil))
	if !strings.Contains(approvals.Header().Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatal("approval routes must deny frames")
	}
}
