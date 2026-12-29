//go:build unix

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/executor/centerexecutor"
)

func TestRunShellWritesLargeHeredoc(t *testing.T) {
	dir := t.TempDir()
	const header = "cat > output.txt <<'EOF'\n"
	const end = "\nEOF"
	line := "literal $HOME and `pwd`\n"
	dataSize := centerprotocol.MaxShellBytes - len(header) - len(end)
	data := strings.Repeat(line, dataSize/len(line)) + strings.Repeat("x", dataSize%len(line))
	result := runShell(t.Context(), dir, header+data+end, new(jobOutput))
	if result.code != 0 || result.output != "" {
		t.Fatalf("result: %+v", result)
	}
	got, err := os.ReadFile(filepath.Join(dir, "output.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != data+"\n" {
		t.Fatalf("heredoc contents differ, wrote %d bytes", len(got))
	}
}

func TestRunShellUsesHostWorkingDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "source.txt"), []byte("host file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZEROLOOP_TEST_SERVICE_ONLY", "executor secret")
	result := runShell(t.Context(), dir, `
printf '%s\n' "$PWD"
cat source.txt
printf 'stderr\n' >&2
test -z "$ZEROLOOP_TEST_SERVICE_ONLY" || exit 99
exit 7
`, new(jobOutput))
	expectedDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	if result.code != 7 || result.output != expectedDir+"\nhost file\nstderr\n" {
		t.Fatalf("result: %+v", result)
	}
}

func TestRunShellCancellationReturnsWithoutWaitingForChild(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	output := new(jobOutput)
	done := make(chan executionResult, 1)
	go func() {
		done <- runShell(ctx, t.TempDir(), `sleep 30 & printf 'started\n'; wait; printf 'finished\n'`, output)
	}()
	deadline := time.NewTimer(3 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for !strings.Contains(output.snapshot(), "started\n") {
		select {
		case <-tick.C:
		case <-deadline.C:
			t.Fatal("job did not start")
		}
	}
	cancel()
	select {
	case result := <-done:
		if !result.cancelled || result.code != 130 || result.output != "started\n" {
			t.Fatalf("result after cancellation: %+v", result)
		}
	case <-deadline.C:
		t.Fatal("job cancellation did not release the runner")
	}
}

func TestPushedJobNeverStartsAfterDeadlineOrCancellation(t *testing.T) {
	for _, scenario := range []struct {
		name      string
		startBy   time.Time
		cancelled bool
		code      int
	}{
		{name: "expired", startBy: time.Now().Add(-time.Second), code: 125},
		{name: "cancelled", startBy: time.Now().Add(time.Minute), cancelled: true, code: 130},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			stop := make(chan struct{})
			if scenario.cancelled {
				close(stop)
			}
			offer := centerexecutor.Offer{StartBy: scenario.startBy, Cancelled: stop}
			result, err := trackJob(t.Context(), jobControl{offer: offer}, func(context.Context, *jobOutput) executionResult {
				t.Error("started a task after cancellation or expiration")
				return executionResult{}
			})
			if err != nil || result.cancelled != scenario.cancelled || result.code != scenario.code {
				t.Fatalf("trackJob = %+v, %v", result, err)
			}
		})
	}
}

func TestShellExit130IsNotCancellation(t *testing.T) {
	result := runShell(t.Context(), t.TempDir(), "exit 130", new(jobOutput))
	if result.code != 130 || result.cancelled {
		t.Fatalf("unexpected result: %+v", result)
	}
}

func TestTimeoutNotExitCode(t *testing.T) {
	r := runShellTimeout(t.Context(), t.TempDir(), "exit 124", new(jobOutput), time.Second)
	if r.timedOut || r.code != 124 {
		t.Fatal(r)
	}
	r = runShellTimeout(t.Context(), t.TempDir(), "exit 0", new(jobOutput), 0)
	if !r.timedOut || r.code != 124 || r.cancelled {
		t.Fatal(r)
	}
}
