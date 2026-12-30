package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/akzj/zeroloop/internal/centerprotocol"
)

func fileCall(t *testing.T, tool string, r centerprotocol.FileRequest, want int) string {
	t.Helper()
	script, err := centerprotocol.EncodeFileJob(tool, r)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if code := fileJob(strings.NewReader(script), &b); code != want || b.Len() > 8192 || !utf8.ValidString(b.String()) {
		t.Fatalf("code=%d len=%d output=%.220s", code, b.Len(), b.String())
	}
	return b.String()
}

func TestFileRoundTrip(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	name := "中文 $(touch injected) 'file'"
	data := "first\r\n第二行\r\nlast"
	if err := os.WriteFile(name, []byte(data), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(name, 0750); err != nil {
		t.Fatal(err)
	}
	version := versionOf([]byte(data))
	got := fileCall(t, centerprotocol.ToolReadFile, centerprotocol.FileRequest{Ranges: []centerprotocol.FileRange{{Path: name, Start: 2, End: 2}}}, 0)
	if !strings.HasSuffix(got, "version="+version+" lines=3 final_newline=false\n2\t第二行\r\nnext_line=3\n") {
		t.Fatal(got)
	}
	replacement := "$(touch injected)\n新内容"
	r := centerprotocol.FileRequest{Path: name, Version: version, Edits: []centerprotocol.FileEdit{{Old: "第二行", New: &replacement}}}
	script, err := centerprotocol.EncodeFileJob(centerprotocol.ToolEditFile, r)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate an old Executor passing the envelope directly to Bash.
	legacy := runShell(t.Context(), dir, "# legacy\n"+script, new(jobOutput))
	if legacy.code != 125 {
		t.Fatal(legacy)
	}
	got = fileCall(t, centerprotocol.ToolEditFile, r, 0)
	want := strings.Replace(data, r.Edits[0].Old, replacement, 1)
	if !strings.Contains(got, "edited version="+versionOf([]byte(want))+"\nedit=1 line=2") || !strings.Contains(got, "- 第二行\n+ $(touch injected)") {
		t.Fatal(got)
	}
	if _, err := os.Stat("injected"); !os.IsNotExist(err) {
		t.Fatal("unexpected execution")
	}
	if got := fileCall(t, centerprotocol.ToolEditFile, r, 1); !strings.Contains(got, "version_conflict") {
		t.Fatal(got)
	}
	buf, err := os.ReadFile(name)
	if err != nil || string(buf) != want {
		t.Fatal(string(buf), err)
	}
	if info, err := os.Stat(name); err != nil || info.Mode().Perm() != 0750 {
		t.Fatal(info, err)
	}
	empty := ""
	r.Version = versionOf(buf)
	r.Edits[0].Old = replacement
	r.Edits[0].New = &empty
	fileCall(t, centerprotocol.ToolEditFile, r, 0)
	if buf, err := os.ReadFile(name); err != nil || string(buf) != "first\r\n\r\nlast" {
		t.Fatal(string(buf), err)
	}
}

func TestFileConflicts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "text")
	data := []byte("aaa\n")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	next := "ok"
	r := centerprotocol.FileRequest{Path: path, Version: versionOf(data), Edits: []centerprotocol.FileEdit{{New: &next}}}
	for old, msg := range map[string]string{"aa": "ambiguous_match", "xxx": "no_match"} {
		r.Edits[0].Old = old
		if got := fileCall(t, centerprotocol.ToolEditFile, r, 1); !strings.Contains(got, msg) {
			t.Fatal(got)
		}
	}
	r.Edits[0].Old = "aaa"
	start := make(chan struct{})
	done := make(chan error, 8)
	for i := range 8 {
		go func() {
			<-start
			req := r
			v := fmt.Sprint(i)
			req.Edits = []centerprotocol.FileEdit{{Old: "aaa", New: &v}}
			var out strings.Builder
			done <- operateFile(centerprotocol.ToolEditFile, req, &out)
		}()
	}
	close(start)
	success := 0
	for range 8 {
		if err := <-done; err == nil {
			success++
		} else if err != errFileConflict {
			t.Fatal(err)
		}
	}
	if success != 1 {
		t.Fatalf("%d successful replacements", success)
	}
}

func TestFileLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "text")
	read := centerprotocol.FileRequest{Ranges: []centerprotocol.FileRange{{Path: path, Start: 1, End: 500}}}
	for _, data := range []string{"a\x00b", "\xff", strings.Repeat("x", maxTextFile+1), strings.Repeat("文", 3000), strings.Repeat(strings.Repeat("行", 100)+"\n", 100)} {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if len(data) > maxTextFile || !utf8.ValidString(data) || strings.ContainsRune(data, 0) {
			fileCall(t, centerprotocol.ToolReadFile, read, 1)
			continue
		}
		got := fileCall(t, centerprotocol.ToolReadFile, read, 0)
		if !strings.Contains(got, "truncated=true") || !(strings.Contains(got, "partial_line=1") || strings.Contains(got, "next_line=")) {
			t.Fatal("missing truncation markers")
		}
	}
	if err := os.Symlink(path, path+".link"); err != nil {
		t.Fatal(err)
	}
	read.Ranges[0].Path = path + ".link"
	fileCall(t, centerprotocol.ToolReadFile, read, 1)
	if err := os.Link(path, path+".other"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	next := "other"
	fileCall(t, centerprotocol.ToolEditFile, centerprotocol.FileRequest{Path: path, Version: versionOf(b), Edits: []centerprotocol.FileEdit{{Old: string(b), New: &next}}}, 1)
}

func TestReadBatch(t *testing.T) {
	t.Chdir(t.TempDir())
	data := strings.Repeat("文", 4000) + "\nsecond\n"
	if err := os.WriteFile("a", []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("b", []byte("last"), 0600); err != nil {
		t.Fatal(err)
	}
	r := centerprotocol.FileRequest{Ranges: []centerprotocol.FileRange{{Path: "a", Start: 1, End: 1}, {Path: "missing", Start: 1, End: 1}, {Path: "a", Start: 2, End: 2}, {Path: "b", Start: 1, End: 1}}}
	got := fileCall(t, centerprotocol.ToolReadFile, r, 1)
	if strings.Count(got, versionOf([]byte(data))) != 2 {
		t.Fatal(got)
	}
	for _, part := range []string{"partial_line=1", "[2]", "file_error:", "2\tsecond", "1\tlast", "1 of 4 ranges failed"} {
		_, rest, ok := strings.Cut(got, part)
		if !ok {
			t.Fatal(part, got)
		}
		got = rest
	}
	for i := range 8 {
		r.Ranges = append(r.Ranges[:i], r.Ranges[0])
	}
	if got := fileCall(t, centerprotocol.ToolReadFile, r, 0); strings.Count(got, "partial_line=1") != 8 {
		t.Fatal(got)
	}
}

func TestBatchEdits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "batch")
	data := []byte("first\nsecond\nlast")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	a, b := "first", "new\nline"
	r := centerprotocol.FileRequest{Path: path, Version: versionOf(data), Edits: []centerprotocol.FileEdit{{Old: "last", New: &a}, {Old: "first", New: &b}}}
	for old, msg := range map[string]string{"ast": "overlap", "missing": "no_match", "s": "ambiguous_match"} {
		r.Edits[1].Old = old
		if got := fileCall(t, centerprotocol.ToolEditFile, r, 1); !strings.Contains(got, msg) {
			t.Fatal(got)
		}
		if buf, err := os.ReadFile(path); err != nil || string(buf) != string(data) {
			t.Fatal(err, string(buf))
		}
	}
	r.Edits[1].Old = "first"
	got := fileCall(t, centerprotocol.ToolEditFile, r, 0)
	want := "new\nline\nsecond\nfirst"
	if buf, err := os.ReadFile(path); err != nil || string(buf) != want || !strings.Contains(got, versionOf([]byte(want))) || !strings.Contains(got, "edit=1 line=3") {
		t.Fatal(err, string(buf), got)
	}
}
