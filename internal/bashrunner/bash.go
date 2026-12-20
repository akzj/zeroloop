// Package bashrunner executes Bash requests for the CLI.
package bashrunner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/agentcli"
)

type Executor struct {
	bash    string
	dir     string
	timeout time.Duration
	limit   int
}

var _ agentcli.Executor = (*Executor)(nil)

func New(dir string, timeout time.Duration, outputLimit int) (*Executor, error) {
	if timeout <= 0 || outputLimit <= 0 {
		return nil, fmt.Errorf("command timeout and output limit must be positive")
	}
	absolute, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(absolute)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%q is not a directory", absolute)
	}
	bash, err := exec.LookPath("bash")
	if err != nil {
		return nil, fmt.Errorf("find Bash: %w", err)
	}
	return &Executor{bash: bash, dir: absolute, timeout: timeout, limit: outputLimit}, nil
}

func (e *Executor) Execute(ctx context.Context, request agentcli.BashRequest) agentcli.BashResult {
	if strings.TrimSpace(request.Command) == "" {
		return agentcli.BashResult{Error: "command is empty"}
	}
	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()

	stdout := limitedBuffer{limit: e.limit}
	stderr := limitedBuffer{limit: e.limit}
	command := exec.CommandContext(ctx, e.bash, "--noprofile", "--norc", "-c", request.Command)
	command.Dir = e.dir
	command.Env = bashEnvironment()
	command.Stdout, command.Stderr = &stdout, &stderr
	command.WaitDelay = time.Second
	configureProcess(command)
	err := command.Run()

	result := agentcli.BashResult{
		Stdout: stdout.data.String(), Stderr: stderr.data.String(),
		Truncated: stdout.truncated || stderr.truncated,
	}
	if command.ProcessState != nil {
		if code := command.ProcessState.ExitCode(); code >= 0 {
			result.ExitCode = &code
		}
	}
	var exit *exec.ExitError
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		result.Error = fmt.Sprintf("command timed out after %s", e.timeout)
	case ctx.Err() != nil:
		result.Error = ctx.Err().Error()
	case err != nil && (!errors.As(err, &exit) || result.ExitCode == nil):
		result.Error = err.Error()
	}
	return result
}

// Do not pass provider credentials or startup hooks to Bash.
func bashEnvironment() []string {
	var env []string
	for _, key := range []string{"PATH", "HOME", "USER", "LANG", "LC_ALL", "LC_CTYPE", "TERM", "TMPDIR"} {
		if value, exists := os.LookupEnv(key); exists {
			env = append(env, key+"="+value)
		}
	}
	if _, exists := os.LookupEnv("PATH"); !exists {
		env = append(env, "PATH=/usr/bin:/bin")
	}
	return env
}

type limitedBuffer struct {
	data      bytes.Buffer
	limit     int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	remaining := b.limit - b.data.Len()
	if len(p) > remaining {
		b.truncated = true
	}
	_, _ = b.data.Write(p[:min(len(p), remaining)])
	return len(p), nil
}
