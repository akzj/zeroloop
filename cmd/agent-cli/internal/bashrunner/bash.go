// Package bashrunner executes Bash requests for the CLI.
package bashrunner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
	"github.com/akzj/zeroloop/internal/jobprocess"
)

type Executor struct {
	bash    string
	dir     string
	timeout time.Duration
	limit   int
}

type process struct {
	cmd     *exec.Cmd
	ctx     context.Context
	cancel  context.CancelFunc
	timeout time.Duration
	stdout  *limitedBuffer
	stderr  *limitedBuffer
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
	var stdout, stderr limitedBuffer
	stdout.limit, stderr.limit = e.limit, e.limit
	waiter, err := e.Start(ctx, request, &stdout, &stderr)
	if err != nil {
		return agentcli.BashResult{Error: err.Error()}
	}
	return waiter.Wait()
}

func (e *Executor) Start(ctx context.Context, request agentcli.BashRequest, stdout, stderr io.Writer) (agentcli.Waiter, error) {
	if strings.TrimSpace(request.Command) == "" {
		return nil, fmt.Errorf("command is empty")
	}
	runCtx, cancel := context.WithTimeout(ctx, e.timeout)
	command := exec.CommandContext(runCtx, e.bash, "--noprofile", "--norc", "-c", request.Command)
	command.Dir = e.dir
	command.Env = bashEnvironment()
	outBuf := &limitedBuffer{limit: e.limit}
	errBuf := &limitedBuffer{limit: e.limit}
	command.Stdout = io.MultiWriter(stdout, outBuf)
	command.Stderr = io.MultiWriter(stderr, errBuf)
	command.WaitDelay = time.Second
	jobprocess.Configure(command)
	if err := command.Start(); err != nil {
		cancel()
		return nil, err
	}
	return &process{cmd: command, ctx: runCtx, cancel: cancel, timeout: e.timeout, stdout: outBuf, stderr: errBuf}, nil
}

func (p *process) Wait() agentcli.BashResult {
	defer p.cancel()
	err := p.cmd.Wait()
	result := agentcli.BashResult{
		Stdout: p.stdout.data.String(), Stderr: p.stderr.data.String(),
		Truncated: p.stdout.truncated || p.stderr.truncated,
	}
	if p.cmd.ProcessState != nil {
		if code := p.cmd.ProcessState.ExitCode(); code >= 0 {
			result.ExitCode = &code
		}
	}
	var exit *exec.ExitError
	switch {
	case errors.Is(p.ctx.Err(), context.DeadlineExceeded):
		result.Error = fmt.Sprintf("command timed out after %s", p.timeout)
	case p.ctx.Err() != nil:
		result.Error = p.ctx.Err().Error()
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
