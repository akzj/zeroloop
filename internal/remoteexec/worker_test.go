package remoteexec

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestValidateShellUsesDecodedBytes(t *testing.T) {
	atLimit := strings.Repeat("é", MaxShellBytes/len("é"))
	if err := ValidateShell(atLimit); err != nil {
		t.Fatal(err)
	}
	if err := ValidateShell(atLimit + "x"); err == nil {
		t.Fatal("accepted a script one byte over the limit")
	}
	if err := ValidateShell(" \n\t"); err == nil {
		t.Fatal("accepted a blank script")
	}
}

func TestServeOnlyFixedTasks(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix fixture")
	}
	dir := t.TempDir()
	data := `{"tasks":{"check":{"argv":["/bin/sh","-c","printf '%s' fixed; printf '%s' detail >&2; exit 7"],"dir":` + string(mustJSON(dir)) + `,"timeout_seconds":2}}}`
	file := filepath.Join(dir, "worker.json")
	if err := os.WriteFile(file, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	registry, err := Load(file)
	if err != nil {
		t.Fatal(err)
	}
	serve := func(req string) Result {
		t.Helper()
		var out bytes.Buffer
		if err := registry.Serve(t.Context(), strings.NewReader(req), &out); err != nil {
			t.Fatal(err)
		}
		var res Result
		if err := json.Unmarshal(out.Bytes(), &res); err != nil {
			t.Fatal(err)
		}
		return res
	}
	got := serve(`{"version":1,"task":"check"}`)
	if got.Version != 1 || got.Error != "" || got.ExitCode == nil || *got.ExitCode != 7 || got.Stdout != "fixed" || got.Stderr != "detail" {
		t.Fatalf("unexpected result: %+v", got)
	}
	for _, req := range []string{`{"version":1,"task":"other"}`, `{"version":1,"task":"check","args":["other"]}`, `{"version":1,"task":"check"}{}`, `{"version":99,"task":"check"}`, strings.Repeat(" ", maxRequest+1)} {
		if res := serve(req); res.Error == "" || res.ExitCode != nil || res.Stdout != "" {
			t.Fatalf("invalid request accepted: %+v", res)
		}
	}
}

func TestWorkerDeadlineAndOutputLimit(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix fixture")
	}
	dir := t.TempDir()
	task := Task{Argv: []string{"/bin/sh", "-c", "/bin/dd if=/dev/zero bs=1024 count=128 2>/dev/null"}, Dir: dir, TimeoutSeconds: 5}
	got := task.run(t.Context())
	if len(got.Stdout) != MaxOutput || !got.Truncated || got.ExitCode == nil || *got.ExitCode != 0 {
		t.Fatalf("bounded output: len=%d, truncated=%v, err=%q", len(got.Stdout), got.Truncated, got.Error)
	}
	task.Argv = []string{"/bin/sh", "-c", "sleep 30"}
	task.TimeoutSeconds = 1
	start := time.Now()
	got = task.run(t.Context())
	if got.Error != "context deadline exceeded" || got.ExitCode != nil || time.Since(start) > 4*time.Second {
		t.Fatalf("worker did not cancel its group: %+v", got)
	}
}

func mustJSON(v string) []byte { raw, _ := json.Marshal(v); return raw }
