package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/keyservice"
)

type streamFixture struct{}

func (streamFixture) ReadPreviewKey(ctx context.Context, user centerpolicy.Subject, s centerprotocol.ImageScope) ([]byte, error) {
	if user.ID != "alice" || s.WorkspaceID != "ws" || s.AgentID != "agent" || s.ID != "draft" {
		return nil, keyservice.ErrDenied
	}
	return make([]byte, 32), nil
}

func TestViewerPreviewKey(t *testing.T) {
	const origin = "https://app.example"
	for _, tc := range []struct {
		origin, id string
		login      bool
		status     int
	}{
		{"", "draft", true, 403}, {origin, "draft", false, 401}, {origin, "history", true, 404}, {origin, "draft", true, 200},
	} {
		mux := http.NewServeMux()
		mux.Handle("GET /{workspace}/{agent}/{attempt}", previewKey(imageLogin(tc.login), streamFixture{}, []string{origin}))
		req := httptest.NewRequest("GET", "/ws/agent/"+tc.id, nil)
		req.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		viewerHeaders(mux).ServeHTTP(w, req)
		if w.Code != tc.status || w.Header().Get("Cache-Control") != "no-store" || w.Code == 200 && w.Body.Len() != 32 {
			t.Fatal(w.Code, w.Header())
		}
	}
}
