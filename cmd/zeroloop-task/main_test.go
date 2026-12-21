package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestTaskCommandPreservesSSHClientContract(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("Unix fixture")
	}
	dir := t.TempDir()
	// No actual SSH or remote task: a fixed local stub records the wire inputs
	// and returns a canned v1 response with a nonzero task exit code.
	const stub = `#!/bin/sh
for argument do last=$argument; done
[ "$last" = zeroloop-worker-v1 ] || exit 21
IFS= read -r input
case "$input" in
  *'"version":1,"task":"fixture"'*) ;;
  *) exit 22 ;;
esac
printf '%s\n' '{"version":1,"stdout":"fixture-out","stderr":"fixture-err","exit_code":7}'
`
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	var out, log bytes.Buffer
	if code := run(t.Context(), []string{"-target", "fixture-ssh", "-timeout", "3s", "fixture"}, &out, &log); code != 7 || out.String() != "fixture-out" || log.String() != "fixture-err" {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out.String(), log.String())
	}
}
