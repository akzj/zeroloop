package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"unicode/utf8"

	"github.com/akzj/zeroloop/internal/centerprotocol"
)

const (
	fileJobArg  = "internal-file-job-v1"
	maxTextFile = 8 << 20
)

var errFileConflict = errors.New("version_conflict: file changed or busy; read_file again")

// The helper runs as an isolated job child so slow filesystem calls remain
// subject to the same deadline and cancellation as Bash. No shell parses data.
func fileJob(in io.Reader, out io.Writer) int {
	raw, err := io.ReadAll(io.LimitReader(in, centerprotocol.MaxShellBytes+1))
	if err == nil {
		var tool string
		var req centerprotocol.FileRequest
		tool, req, err = centerprotocol.DecodeFileJob(string(raw))
		if err == nil {
			err = operateFile(tool, req, out)
		}
	}
	if err != nil {
		fmt.Fprintln(out, "file_error:", err)
		return 1
	}
	return 0
}

func versionOf(data []byte) string { return fmt.Sprintf("%x", sha256.Sum256(data)) }

func readText(f *os.File) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(f, maxTextFile+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxTextFile || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return nil, errors.New("expected UTF-8 text without NUL, at most 8 MiB")
	}
	return data, nil
}

func operateFile(tool string, r centerprotocol.FileRequest, out io.Writer) error {
	if tool == centerprotocol.ToolReadFile {
		return readRanges(r.Ranges, out)
	}
	return withText(r.Path, true, func(f *os.File, current os.FileInfo, data []byte, version string) error {
		if version != r.Version {
			return errFileConflict
		}
		next, preview, err := planEdits(data, r.Edits)
		if err != nil {
			return err
		}
		if err := replaceText(f, current, r.Path, data, next); err != nil {
			return err
		}
		fmt.Fprintf(out, "edited version=%s\n%s", versionOf(next), preview)
		return nil
	})
}

func withText(path string, edit bool, visit func(*os.File, os.FileInfo, []byte, string) error) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("expected a regular file, not a symlink or special file")
	}
	flags := os.O_RDONLY | syscall.O_NONBLOCK | syscall.O_NOFOLLOW
	if edit {
		flags = os.O_RDWR | syscall.O_NONBLOCK | syscall.O_NOFOLLOW
	}
	f, err := os.OpenFile(path, flags, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(info, current) {
		return errFileConflict
	}
	if edit {
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return errFileConflict
		}
		if !sameFileAtPath(current, path) {
			return errFileConflict
		}
	}
	data, err := readText(f)
	if err != nil {
		return err
	}
	version := versionOf(data)
	return visit(f, current, data, version)
}

// Render identical paths together from one snapshot, retaining only bounded
// previews between files. Preserve request order, including failed ranges.
func readRanges(ranges []centerprotocol.FileRange, out io.Writer) error {
	pages := make([]strings.Builder, len(ranges))
	groups := make(map[string][]int)
	for i, r := range ranges {
		groups[r.Path] = append(groups[r.Path], i)
	}
	budget := 8192/len(ranges) - 450
	failed := 0
	for path, indices := range groups {
		err := withText(path, false, func(_ *os.File, _ os.FileInfo, data []byte, version string) error {
			for _, i := range indices {
				r := ranges[i]
				if err := showLines(data, version, r.Start, r.End, budget, &pages[i]); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			failed += len(indices)
			for _, i := range indices {
				fmt.Fprintf(&pages[i], "file_error: %s\n", shortText(err.Error(), 400))
			}
		}
	}
	for i, r := range ranges {
		fmt.Fprintf(out, "[%d] %s:%d-%d\n%s", i+1, shortText(fmt.Sprintf("%q", r.Path), 140), r.Start, r.End, pages[i].String())
	}
	if failed > 0 {
		return fmt.Errorf("%d of %d ranges failed", failed, len(ranges))
	}
	return nil
}

func planEdits(data []byte, edits []centerprotocol.FileEdit) ([]byte, string, error) {
	type match struct {
		index, pos int
		edit       centerprotocol.FileEdit
	}
	matches := make([]match, 0, len(edits))
	size := len(data)
	for i, e := range edits {
		old := []byte(e.Old)
		pos := bytes.Index(data, old)
		if pos < 0 {
			return nil, "", fmt.Errorf("no_match: edit %d", i+1)
		}
		if bytes.Contains(data[pos+1:], old) {
			return nil, "", fmt.Errorf("ambiguous_match: edit %d needs more context", i+1)
		}
		size += len(*e.New) - len(old)
		matches = append(matches, match{i + 1, pos, e})
	}
	sort.Slice(matches, func(i, j int) bool { return matches[i].pos < matches[j].pos })
	for i := 1; i < len(matches); i++ {
		prev := matches[i-1]
		if matches[i].pos < prev.pos+len(prev.edit.Old) {
			return nil, "", fmt.Errorf("overlap: edits %d and %d", prev.index, matches[i].index)
		}
	}
	if size > maxTextFile {
		return nil, "", errors.New("edited file exceeds 8 MiB")
	}
	next := make([]byte, 0, size)
	var preview strings.Builder
	offset, line := 0, 1
	for _, m := range matches {
		unchanged := data[offset:m.pos]
		next = append(next, unchanged...)
		next = append(next, *m.edit.New...)
		line += bytes.Count(unchanged, []byte{'\n'})
		fmt.Fprintf(&preview, "edit=%d line=%d\n", m.index, line)
		for _, part := range []struct{ sign, text string }{{"-", m.edit.Old}, {"+", *m.edit.New}} {
			text := shortText(part.text, 1000/len(edits))
			fmt.Fprintf(&preview, "%s %s\n", part.sign, strings.ReplaceAll(text, "\n", "\n"+part.sign+" "))
		}
		line += strings.Count(m.edit.Old, "\n")
		offset = m.pos + len(m.edit.Old)
	}
	next = append(next, data[offset:]...)
	if bytes.Equal(next, data) {
		return nil, "", errors.New("edits produce no change")
	}
	return next, preview.String(), nil
}

func sameFileAtPath(info os.FileInfo, path string) bool {
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, current) || info.Mode() != current.Mode() || !info.ModTime().Equal(current.ModTime()) || info.Size() != current.Size() {
		return false
	}
	a, b := info.Sys().(*syscall.Stat_t), current.Sys().(*syscall.Stat_t)
	return a.Uid == b.Uid && a.Gid == b.Gid && a.Nlink == b.Nlink
}

// Serialize cooperating writers with flock and recheck the pathname and
// contents before rename. Non-cooperating external writers cannot be locked out.
func replaceText(f *os.File, info os.FileInfo, path string, original, next []byte) error {
	stat := info.Sys().(*syscall.Stat_t)
	if stat.Nlink != 1 || int(stat.Uid) != os.Geteuid() || info.Mode()&(os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0 {
		return errors.New("editing requires a single-link, user-owned regular file without special mode bits")
	}
	// Preserve the kernel's resolution of symlink/.. components.
	dir, _ := filepath.Split(path)
	if dir == "" {
		dir = "."
	}
	tmp, err := os.CreateTemp(dir, ".zl-edit-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	ti, err := tmp.Stat()
	if err != nil {
		return err
	}
	if ti.Sys().(*syscall.Stat_t).Gid != stat.Gid {
		if err := tmp.Chown(-1, int(stat.Gid)); err != nil {
			return err
		}
	}
	if _, err = tmp.Write(next); err != nil {
		return err
	}
	if err = tmp.Chmod(info.Mode().Perm()); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	fresh, err := readText(f)
	if err != nil || !bytes.Equal(original, fresh) || !sameFileAtPath(info, path) {
		return errFileConflict
	}
	return os.Rename(tmp.Name(), path)
}

func shortText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "… [truncated]"
}

func showLines(data []byte, version string, start, end, budget int, out io.Writer) error {
	lines := bytes.Count(data, []byte{'\n'})
	if len(data) > 0 && data[len(data)-1] != '\n' {
		lines++
	}
	fmt.Fprintf(out, "version=%s lines=%d final_newline=%t\n", version, lines, len(data) > 0 && data[len(data)-1] == '\n')
	used := 0
	for n := 1; n <= end && len(data) > 0; n++ {
		line, rest, _ := bytes.Cut(data, []byte{'\n'})
		data = rest
		if n < start {
			continue
		}
		if used+len(line)+12 > budget {
			if used > 0 {
				fmt.Fprintf(out, "truncated=true next_line=%d\n", n)
				return nil
			}
			fmt.Fprintf(out, "%d\t%s\ntruncated=true partial_line=%d use exec_command for the full line\n", n, shortText(string(line), budget-32), n)
			return nil
		}
		written, err := fmt.Fprintf(out, "%d\t%s\n", n, line)
		if err != nil {
			return err
		}
		used += written
	}
	if end < lines {
		fmt.Fprintf(out, "next_line=%d\n", end+1)
	}
	return nil
}
