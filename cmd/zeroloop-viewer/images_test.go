package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/json"
	"errors"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/keyservice"
)

type imageLogin bool

func (l imageLogin) User(*http.Request) (centerpolicy.Subject, error) {
	if !l {
		return centerpolicy.Subject{}, errors.New("login")
	}
	return centerpolicy.Subject{Issuer: "issuer", ID: "alice"}, nil
}

type viewerImageFixture struct{ grant keyservice.ImageGrant }

func (f viewerImageFixture) CreateImageKey(_ context.Context, u centerpolicy.Subject, q keyservice.ImageRequest) (*keyservice.ImageGrant, error) {
	if u.ID != "alice" || q.Scope.ID != "m" {
		return nil, keyservice.ErrDenied
	}
	g := f.grant
	g.Key = bytes.Clone(g.Key)
	return &g, nil
}
func (f viewerImageFixture) OpenImageKey(ctx context.Context, u centerpolicy.Subject, q centerprotocol.ImageScope) (*keyservice.ImageGrant, error) {
	return f.CreateImageKey(ctx, u, keyservice.ImageRequest{Scope: q})
}
func TestImageViewerOriginAndHistory(t *testing.T) {
	dir := t.TempDir()
	const origin = "https://center.test"
	scope := centerprotocol.ImageScope{ChatRef: centerprotocol.ChatRef{WorkspaceID: "ws", AgentID: "a"}, ID: "m"}
	key := bytes.Repeat([]byte{1}, 32)
	ref := centerprotocol.ImageRef{Direction: centerprotocol.ChatUser, Format: 4, Count: 1, Version: strings.Repeat("a", 32), Wrapped: "a2V5"}
	var img bytes.Buffer
	if err := png.Encode(&img, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	plain, _ := json.Marshal(map[string]any{"images": [][]byte{img.Bytes()}})
	block, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(block)
	nonce := make([]byte, gcm.NonceSize())
	blob := gcm.Seal(nonce, nonce, plain, scope.AAD(ref))
	ref.Digest = centerprotocol.ImageDigest(blob)
	path := filepath.Join(dir, ref.Digest)
	if err := os.WriteFile(path, blob, 0600); err != nil {
		t.Fatal(err)
	}
	keys := viewerImageFixture{keyservice.ImageGrant{Key: key, Ref: ref}}
	for _, tc := range []struct {
		origin string
		login  bool
		want   int
	}{{origin, true, 200}, {origin, false, 401}, {"https://other.test", true, 403}} {
		r := httptest.NewRequest("POST", "/v1/image-keys", strings.NewReader(`{"scope":{"workspace_id":"ws","agent_id":"a","id":"m"},"count":1,"format":4}`))
		r.Header.Set("Origin", tc.origin)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		viewerHeaders(imageCreate(imageLogin(tc.login), keys, []string{origin})).ServeHTTP(w, r)
		if w.Code != tc.want || w.Header().Get("Cache-Control") != "no-store" || tc.want == 403 && w.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatalf("create %d", w.Code)
		}
	}
	open := func(login bool) *httptest.ResponseRecorder {
		r := httptest.NewRequest("GET", "/images/ws/a/m", nil)
		r.SetPathValue("workspace", "ws")
		r.SetPathValue("agent", "a")
		r.SetPathValue("message", "m")
		w := httptest.NewRecorder()
		viewerHeaders(imageHistory(imageLogin(login), keys, dir)).ServeHTTP(w, r)
		return w
	}
	if open(false).Code != 303 {
		t.Fatal("no login redirect")
	}
	w := open(true)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "data:image/png;base64,") || w.Header().Get("Access-Control-Allow-Origin") != "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("invalid history: %d", w.Code)
	}
	blob[len(blob)-1] ^= 1
	if err := os.WriteFile(path, blob, 0600); err != nil {
		t.Fatal(err)
	}
	if open(true).Code != 503 {
		t.Fatal("tampering not detected")
	}
}

func TestViewerSealedText(t *testing.T) {
	scope := centerprotocol.ImageScope{ChatRef: centerprotocol.ChatRef{WorkspaceID: "ws", AgentID: "a"}, ID: "m"}
	ref := centerprotocol.ImageRef{Direction: centerprotocol.ChatUser, Format: 4, Version: strings.Repeat("b", 32), Wrapped: "a2V5"}
	key := bytes.Repeat([]byte{2}, 32)
	block, _ := aes.NewCipher(key)
	gcm, _ := cipher.NewGCM(block)
	nonce := make([]byte, gcm.NonceSize())
	blob := gcm.Seal(nonce, nonce, []byte(`{"text":"文字 <b>private</b>","images":[]}`), scope.AAD(ref))
	ref.Digest = centerprotocol.ImageDigest(blob)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ref.Digest), blob, 0600); err != nil {
		t.Fatal(err)
	}
	keys := viewerImageFixture{keyservice.ImageGrant{Key: key, Ref: ref}}
	mux := http.NewServeMux()
	mux.Handle("GET /images/{workspace}/{agent}/{message}", imageHistory(imageLogin(true), keys, dir, "https://center.test"))
	w := httptest.NewRecorder()
	viewerHeaders(mux).ServeHTTP(w, httptest.NewRequest("GET", "/images/ws/a/m", nil))
	if w.Code != 200 || !strings.Contains(w.Body.String(), "文字 &lt;b&gt;private&lt;/b&gt;") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("text view %d", w.Code)
	}
	for _, tc := range []struct {
		origin string
		login  bool
		want   int
	}{
		{"", true, 403}, {"https://other.test", true, 403}, {"https://center.test", false, 401}, {"https://center.test", true, 200},
	} {
		m := http.NewServeMux()
		m.Handle("GET /images/{workspace}/{agent}/{message}", imageHistory(imageLogin(tc.login), keys, dir, "https://center.test"))
		req := httptest.NewRequest("GET", "/images/ws/a/m?format=json", nil)
		req.Header.Set("Origin", tc.origin)
		out := httptest.NewRecorder()
		viewerHeaders(m).ServeHTTP(out, req)
		if out.Code != tc.want || out.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("origin %q: %d", tc.origin, out.Code)
		}
		if tc.want == 403 && out.Header().Get("Access-Control-Allow-Origin") != "" {
			t.Fatal("unexpected CORS grant")
		}
		if tc.want == 200 {
			var data struct {
				Text   string
				Images []string
			}
			if out.Header().Get("Access-Control-Allow-Origin") != tc.origin || out.Header().Get("Access-Control-Allow-Credentials") != "true" || json.Unmarshal(out.Body.Bytes(), &data) != nil || data.Text != "文字 <b>private</b>" || data.Images == nil || len(data.Images) != 0 {
				t.Fatal("invalid message JSON")
			}
		}
	}
}

func TestViewerSessionStatus(t *testing.T) {
	const origin = "https://ui.fixture"
	for _, tc := range []struct {
		source string
		login  imageLogin
		status int
	}{
		{origin, true, 204}, {origin, false, 401}, {"https://other.fixture", true, 403}, {"", false, 403},
	} {
		r := httptest.NewRequest("GET", "https://viewer.fixture/v1/session/status", nil)
		r.Header.Set("Origin", tc.source)
		w := httptest.NewRecorder()
		sessionStatus(tc.login, []string{origin}).ServeHTTP(w, r)
		if w.Code != tc.status || w.Body.Len() != 0 {
			t.Fatalf("%v: %d %s", tc, w.Code, w.Body.String())
		}
		allowed := w.Header().Get("Access-Control-Allow-Origin") == origin && w.Header().Get("Access-Control-Allow-Credentials") == "true"
		if allowed != (tc.source == origin) {
			t.Fatalf("unexpected CORS: %v", w.Header())
		}
	}
}
