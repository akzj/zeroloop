//go:build darwin || linux

package bashrunner

import (
	"context"
	"io"
	"syscall"
	"testing"
	"time"

	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
)

func TestBashStartsInNewSession(t *testing.T) {
	executor, err := New(t.TempDir(), 5*time.Second, 4096)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	waiter, err := executor.Start(ctx, agentcli.BashRequest{Command: "exec sleep 30"}, io.Discard, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		waiter.Wait()
	}()
	pid := waiter.(*process).cmd.Process.Pid
	sid, _, errno := syscall.Syscall(syscall.SYS_GETSID, uintptr(pid), 0, 0)
	if errno != 0 {
		t.Fatalf("get Bash session: %v", errno)
	}
	if int(sid) != pid {
		t.Errorf("Bash session = %d, want its own session %d", sid, pid)
	}
	pgid, err := syscall.Getpgid(pid)
	if err != nil || pgid != pid {
		t.Errorf("Bash process group = %d, %v; want %d for cancellation", pgid, err, pid)
	}
}
