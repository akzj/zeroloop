package center

import (
	"io/fs"
	"net/http"
	"os"
	"path"
	"strings"
)

// spaFS serves the product React SPA from an embed.FS or an optional on-disk
// directory (-web-dir). Authenticated HTML routes fall back to index.html for
// deep links; unauthenticated HTML requests redirect to login.
type spaFS struct {
	root   http.FileSystem
	userOK func(*http.Request) bool
}

func newSPA(root fs.FS, webDir string, userOK func(*http.Request) bool) (http.Handler, error) {
	var files http.FileSystem
	if webDir != "" {
		st, err := os.Stat(webDir)
		if err != nil || !st.IsDir() {
			return nil, err
		}
		files = http.Dir(webDir)
	} else {
		sub, err := fs.Sub(root, "dist")
		if err != nil {
			return nil, err
		}
		files = http.FS(sub)
	}
	return &spaFS{root: files, userOK: userOK}, nil
}

func (s *spaFS) ServeHTTP(out http.ResponseWriter, r *http.Request) {
	reqPath := path.Clean("/" + r.URL.Path)
	if reqPath != "/" && strings.HasSuffix(r.URL.Path, "/") {
		reqPath += "/"
	}
	// Catch-all must not absorb API/auth or non-GET verbs (keeps 404s on Web口).
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.NotFound(out, r)
		return
	}
	if strings.HasPrefix(reqPath, "/v1/") || strings.HasPrefix(reqPath, "/auth/") {
		http.NotFound(out, r)
		return
	}

	// Static assets (hashed Vite bundles) may be cached; HTML stays no-store.
	if strings.HasPrefix(reqPath, "/assets/") {
		s.serveFile(out, r, reqPath, "public, max-age=31536000, immutable")
		return
	}
	if reqPath == "/favicon.svg" || reqPath == "/icons.svg" {
		s.serveFile(out, r, reqPath, "public, max-age=3600")
		return
	}

	if !s.userOK(r) {
		http.Redirect(out, r, "/auth/login", http.StatusSeeOther)
		return
	}

	// Deep-link / shell routes: always the SPA entry.
	if reqPath == "/" || reqPath == "/index.html" || strings.HasPrefix(reqPath, "/app") {
		s.serveIndex(out, r)
		return
	}

	// Prefer a real file when present (e.g. future public/*.txt).
	if f, err := s.root.Open(strings.TrimPrefix(reqPath, "/")); err == nil {
		defer f.Close()
		if st, err := f.Stat(); err == nil && !st.IsDir() {
			out.Header().Set("Cache-Control", "no-store")
			http.ServeContent(out, r, st.Name(), st.ModTime(), f)
			return
		}
	}
	s.serveIndex(out, r)
}

func (s *spaFS) serveIndex(out http.ResponseWriter, r *http.Request) {
	out.Header().Set("Cache-Control", "no-store")
	out.Header().Set("Content-Type", "text/html; charset=utf-8")
	f, err := s.root.Open("index.html")
	if err != nil {
		http.Error(out, "ui unavailable", http.StatusInternalServerError)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		http.Error(out, "ui unavailable", http.StatusInternalServerError)
		return
	}
	http.ServeContent(out, r, "index.html", st.ModTime(), f)
}

func (s *spaFS) serveFile(out http.ResponseWriter, r *http.Request, reqPath, cache string) {
	f, err := s.root.Open(strings.TrimPrefix(reqPath, "/"))
	if err != nil {
		http.NotFound(out, r)
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || st.IsDir() {
		http.NotFound(out, r)
		return
	}
	out.Header().Set("Cache-Control", cache)
	http.ServeContent(out, r, st.Name(), st.ModTime(), f)
}
