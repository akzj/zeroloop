package remoteexec

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/executor/jobprocess"
)

type Task struct {
	Argv           []string `json:"argv"`
	Dir            string   `json:"dir"`
	TimeoutSeconds int      `json:"timeout_seconds"`
}

type Registry struct {
	Tasks map[string]Task `json:"tasks"`
}

func Load(path string) (Registry, error) {
	f, err := os.Open(path)
	if err != nil {
		return Registry{}, err
	}
	defer f.Close()
	var r Registry
	if err := decode(f, maxConfig, &r); err != nil {
		return Registry{}, fmt.Errorf("worker config: %w", err)
	}
	if len(r.Tasks) == 0 {
		return Registry{}, fmt.Errorf("worker config requires registered tasks")
	}
	for name, t := range r.Tasks {
		if !ValidTask(name) || len(t.Argv) == 0 || !filepath.IsAbs(t.Argv[0]) || !filepath.IsAbs(t.Dir) || t.TimeoutSeconds < 1 || t.TimeoutSeconds > 300 {
			return Registry{}, fmt.Errorf("invalid worker task %q: require an absolute executable and directory, and timeout_seconds 1–300", name)
		}
	}
	return r, nil
}

// Serve handles exactly one request; sshd owns authentication and admission.
func (r Registry) Serve(ctx context.Context, in io.Reader, out io.Writer) error {
	type input struct {
		req request
		err error
	}
	pending := make(chan input, 1)
	// A peer that never closes input cannot hold the worker indefinitely.
	readCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	go func() { var req request; err := decode(in, maxRequest, &req); pending <- input{req, err} }()
	res := Result{Version: version}
	select {
	case <-readCtx.Done():
		res.Error = "request read canceled or timed out"
	case received := <-pending:
		if received.err != nil || received.req.Version != version || !ValidTask(received.req.Task) {
			res.Error = "invalid worker request"
			break
		}
		res = r.Run(ctx, received.req.Task)
	}
	return json.NewEncoder(out).Encode(res)
}

// Run executes only a registered task in the worker's local registry.
func (r Registry) Run(ctx context.Context, name string) Result {
	if task, ok := r.Tasks[name]; ok {
		return task.run(ctx)
	}
	return Result{Version: version, Error: "task is not registered on worker"}
}

func (t Task) run(ctx context.Context) Result {
	res := Result{Version: version}
	if runtime.GOOS == "windows" || runtime.GOOS == "plan9" {
		res.Error = "worker requires Unix"
		return res
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(t.TimeoutSeconds)*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, t.Argv[0], t.Argv[1:]...)
	command.Dir = t.Dir
	command.Env = []string{"PATH=/usr/bin:/bin", "LANG=C"}
	command.WaitDelay = time.Second
	jobprocess.Configure(command)
	out, errOut := &capture{limit: MaxOutput}, &capture{limit: MaxOutput}
	command.Stdout, command.Stderr = out, errOut
	err := command.Run()
	// Keep the decoded wire output bounded even if a task emits binary data,
	// or a byte cap cuts a UTF-8 sequence in half.
	res.Stdout = strings.ToValidUTF8(out.data.String(), "?")
	res.Stderr = strings.ToValidUTF8(errOut.data.String(), "?")
	res.Truncated = out.truncated || errOut.truncated
	if ctx.Err() != nil {
		res.Error = ctx.Err().Error()
		return res
	}
	var exit *exec.ExitError
	if err != nil && (!errors.As(err, &exit) || exit.ExitCode() < 0) {
		res.Error = "worker task could not complete"
		return res
	}
	code := command.ProcessState.ExitCode()
	res.ExitCode = &code
	return res
}

type capture struct {
	data      bytes.Buffer
	limit     int
	truncated bool
}

func (c *capture) Write(p []byte) (int, error) {
	n := min(len(p), c.limit-c.data.Len())
	_, _ = c.data.Write(p[:n])
	c.truncated = c.truncated || n < len(p)
	return len(p), nil
}
