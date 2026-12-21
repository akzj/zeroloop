package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/akzj/zeroloop/internal/remoteexec"
)

func TestExecutorServesExistingForcedCommand(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix fixture")
	}
	program := "/usr/bin/true"
	if _, err := os.Stat(program); err != nil {
		program = "/bin/true"
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "registry.json")
	raw, err := json.Marshal(remoteexec.Registry{Tasks: map[string]remoteexec.Task{"fixture": {Argv: []string{program}, Dir: dir, TimeoutSeconds: 2}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	args := []string{"serve", "-config", path}
	t.Setenv("SSH_ORIGINAL_COMMAND", "unexpected-command")
	var rejected bytes.Buffer
	if code := run(t.Context(), args, strings.NewReader(""), &rejected, io.Discard); code != 2 || rejected.Len() != 0 {
		t.Fatal("forced command changed or replied on a rejected channel")
	}
	// Keep the literal wire command to catch accidental protocol renaming.
	t.Setenv("SSH_ORIGINAL_COMMAND", "zeroloop-worker-v1")
	for _, tc := range []struct {
		task string
		ok   bool
	}{{"fixture", true}, {"not-registered", false}} {
		var out, log bytes.Buffer
		input := strings.NewReader(`{"version":1,"task":"` + tc.task + `"}`)
		if code := run(t.Context(), args, input, &out, &log); code != 0 || log.Len() != 0 {
			t.Fatalf("serve exit %d: %s", code, log.String())
		}
		var res remoteexec.Result
		if err := json.Unmarshal(out.Bytes(), &res); err != nil || res.Version != 1 {
			t.Fatalf("invalid wire reply: %+v %v", res, err)
		}
		if tc.ok {
			if res.Error != "" || res.ExitCode == nil || *res.ExitCode != 0 {
				t.Fatalf("registered task failed: %+v", res)
			}
		} else if res.Error == "" || res.ExitCode != nil {
			t.Fatalf("unregistered task dispatched: %+v", res)
		}
	}
}

func TestExecutorDoesNotHostInferenceOrClient(t *testing.T) {
	for _, sub := range []string{"infer", "run"} {
		if code := run(t.Context(), []string{sub}, strings.NewReader(""), io.Discard, io.Discard); code != 2 {
			t.Fatalf("%s accepted: %d", sub, code)
		}
	}
}
