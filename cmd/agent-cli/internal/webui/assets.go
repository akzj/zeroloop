package webui

import (
	"os"
	"path/filepath"
	"runtime"
)

// ResolveIndexPath finds a live index.html for hot reload.
// Explicit path wins; otherwise walk up from cwd and the package dir.
func ResolveIndexPath(explicit string) string {
	if explicit != "" {
		if st, err := os.Stat(explicit); err == nil && !st.IsDir() {
			abs, err := filepath.Abs(explicit)
			if err == nil {
				return abs
			}
			return explicit
		}
		return ""
	}
	candidates := []string{}
	if wd, err := os.Getwd(); err == nil {
		candidates = append(candidates, walkForIndex(wd)...)
	}
	if _, file, _, ok := runtime.Caller(0); ok {
		candidates = append(candidates, walkForIndex(filepath.Dir(file))...)
	}
	seen := map[string]struct{}{}
	for _, path := range candidates {
		if path == "" {
			continue
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			continue
		}
		if _, ok := seen[abs]; ok {
			continue
		}
		seen[abs] = struct{}{}
		if st, err := os.Stat(abs); err == nil && !st.IsDir() {
			return abs
		}
	}
	return ""
}

func walkForIndex(start string) []string {
	var out []string
	dir := start
	for i := 0; i < 12; i++ {
		out = append(out,
			filepath.Join(dir, "index.html"),
			filepath.Join(dir, "cmd", "agent-cli", "internal", "webui", "index.html"),
			filepath.Join(dir, "internal", "webui", "index.html"),
		)
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return out
}

func loadIndex(path string) ([]byte, error) {
	if path == "" {
		return append([]byte(nil), indexHTML...), nil
	}
	return os.ReadFile(path)
}
