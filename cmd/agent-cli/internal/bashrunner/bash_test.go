package bashrunner_test

import (
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/bashrunner"
)

func TestBashReportsExitCodeAndTruncatesOutput(t *testing.T) {
	executor, err := bashrunner.New(t.TempDir(), time.Second, 4)
	if err != nil {
		t.Fatal(err)
	}
	result := executor.Execute(t.Context(), agentcli.BashRequest{Command: "printf 123456; printf err >&2; exit 7"})
	if result.Stdout != "1234" || result.Stderr != "err" || result.ExitCode == nil ||
		*result.ExitCode != 7 || result.Error != "" || !result.Truncated {
		t.Fatalf("unexpected command result: %+v", result)
	}
}

func TestBashReturnsWhenCommandTimesOut(t *testing.T) {
	executor, err := bashrunner.New(t.TempDir(), 25*time.Millisecond, 4096)
	if err != nil {
		t.Fatal(err)
	}
	result := executor.Execute(t.Context(), agentcli.BashRequest{Command: "sleep 30; printf unexpected"})
	if !strings.Contains(result.Error, "timed out") || result.Stdout != "" {
		t.Fatalf("unexpected timeout result: %+v", result)
	}
}
