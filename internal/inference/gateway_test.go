package inference

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestGatewayRoutesOnlyAuthenticatedModelRequests(t *testing.T) {
	const middle = "fixture-middle-service-token"
	const worker = "fixture-worker-service-token"
	const upstream = "fixture-upstream-service-token"
	var calls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer "+upstream || r.Header.Get("X-Fixture") != "" || r.Method != "POST" {
			t.Error("unexpected forwarded header or method")
		}
		var request map[string]json.RawMessage
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || string(request["model"]) != `"local"` {
			t.Errorf("unexpected forwarded request: %v", err)
		}
		switch r.URL.Path {
		case "/backend/chat/completions":
			if string(request["messages"]) != `[{"role":"user","content":"hello"}]` {
				t.Error("missing model input")
			}
			_, _ = io.WriteString(w, `{"choices":[]}`)
		case "/backend/responses":
			if string(request["input"]) != `"hello"` {
				t.Error("missing model input")
			}
			_, _ = io.WriteString(w, `{"output":[]}`)
		default:
			t.Errorf("unexpected upstream path %q", r.URL.Path)
		}
	}))
	defer backend.Close()
	g, err := New(backend.URL+"/backend", middle, upstream, []string{"local"})
	if err != nil {
		t.Fatal(err)
	}
	h := g.Handler()
	for _, c := range []struct {
		name, path, token, body, wantBody string
		code                              int
	}{
		{"missing bearer", "/v1/responses", "", `{"model":"local"}`, "", 401},
		{"worker bearer", "/v1/responses", worker, `{"model":"local"}`, "", 401},
		{"unlisted model", "/v1/responses", middle, `{"model":"other"}`, "", 400},
		{"unsupported endpoint", "/v1/models", middle, `{"model":"local"}`, "", 404},
		{"streaming", "/v1/responses", middle, `{"model":"local","stream":true}`, "", 400},
		{"background", "/v1/responses", middle, `{"model":"local","background":true}`, "", 400},
		{"hosted tool", "/v1/responses", middle, `{"model":"local","tools":[{"type":"web_search"}]}`, "", 400},
		{"ambiguous field", "/v1/responses", middle, `{"model":"local","Model":"other"}`, "", 400},
		{"chat", "/v1/chat/completions", middle, `{"model":"local","messages":[{"role":"user","content":"hello"}]}`, `{"choices":[]}`, 200},
		{"responses", "/v1/responses", middle, `{"model":"local","input":"hello","tools":[{"type":"function","name":"wait"}]}`, `{"output":[]}`, 200},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest("POST", c.path, strings.NewReader(c.body))
			if c.token != "" {
				r.Header.Set("Authorization", "Bearer "+c.token)
			}
			r.Header.Set("X-Fixture", "must not be forwarded")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != c.code || (c.wantBody != "" && w.Body.String() != c.wantBody) {
				t.Fatalf("HTTP %d: %s", w.Code, w.Body)
			}
		})
	}
	if calls.Load() != 2 {
		t.Fatalf("upstream calls = %d, want 2", calls.Load())
	}
}

func TestGatewayDoesNotExposeUpstreamRedirectOrError(t *testing.T) {
	const token = "fixture-gateway-token"
	var redirected atomic.Bool
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/private" {
			redirected.Store(true)
			return
		}
		w.Header().Set("Location", "/private")
		w.Header().Set("X-Upstream", "private data")
		http.Error(w, "private data", http.StatusTemporaryRedirect)
	}))
	defer backend.Close()
	g, err := New(backend.URL, token, "", []string{"local"})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/v1/responses", strings.NewReader(`{"model":"local"}`))
	r.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	g.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusBadGateway || redirected.Load() || w.Header().Get("Location") != "" || w.Header().Get("X-Upstream") != "" || strings.Contains(w.Body.String(), "private") {
		t.Fatalf("upstream redirect/error crossed boundary: %d %q", w.Code, w.Body)
	}
}
