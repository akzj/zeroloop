package main

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/cmd/zeroloop-center/ui"
)

func TestSPARequiresLoginAndServesIndex(t *testing.T) {
	h, err := newSPA(ui.Dist, "", func(*http.Request) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	h.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/app/admin", nil))
	if res.Code != http.StatusSeeOther || res.Header().Get("Location") != "/auth/login" {
		t.Fatalf("want login redirect, got %d %q", res.Code, res.Header().Get("Location"))
	}

	ok, err := newSPA(ui.Dist, "", func(*http.Request) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	res = httptest.NewRecorder()
	ok.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/app/workspaces", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("index: %d", res.Code)
	}
	if ct := res.Header().Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("content-type: %q", ct)
	}
	if res.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("cache: %q", res.Header().Get("Cache-Control"))
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), "root") {
		t.Fatalf("missing spa markup: %s", body)
	}
}

func TestSPAServesAssetsFromWebDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<div id=\"root\"></div>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "assets"), 0o755); err != nil {
		t.Fatal(err)
	}
	asset := filepath.Join(dir, "assets", "app.js")
	if err := os.WriteFile(asset, []byte("console.log(1)"), 0o644); err != nil {
		t.Fatal(err)
	}
	h, err := newSPA(ui.Dist, dir, func(*http.Request) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	res := httptest.NewRecorder()
	h.ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/assets/app.js", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("asset: %d", res.Code)
	}
	if res.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("asset cache: %q", res.Header().Get("Cache-Control"))
	}
}
