package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centerexecutor"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centerstore"
)

type jobControl struct {
	client    *http.Client
	origin    string
	offer     centerexecutor.Offer
	master    []byte
	recipient [32]byte
}

func (c jobControl) call(ctx context.Context, action string, size int, env centersecret.Envelope, result any) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	body, err := json.Marshal(centerstore.JobOutputUpdate{DispatchID: c.offer.DispatchID, Size: size, Envelope: env})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.origin+"/v1/jobs/"+c.offer.JobID+"/"+action, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := c.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("executor job %s: HTTP %d", action, res.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(result)
}

func (c jobControl) cancelled(ctx context.Context) (bool, error) {
	var result struct {
		CancelRequested bool `json:"cancel_requested"`
	}
	err := c.call(ctx, "control", 0, centersecret.Envelope{}, &result)
	return result.CancelRequested, err
}

func (c jobControl) publish(ctx context.Context, out string) error {
	env, err := centersecret.Seal(c.master, c.recipient, []byte(out))
	if err != nil {
		return err
	}
	var result struct{}
	return c.call(ctx, "output", len(out), env, &result)
}

type jobOutput struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *jobOutput) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	n := min(len(p), centerstore.MaxJobOutput-o.buf.Len())
	o.buf.Write(p[:n])
	return len(p), nil
}
func (o *jobOutput) snapshot() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

type executionResult struct {
	code   int
	output string
	err    error
}

// trackJob polls cancellation separately from task execution. The Executor
// acknowledges completion only after its child process has stopped.
func trackJob(ctx context.Context, control jobControl, run func(context.Context, *jobOutput) executionResult) (executionResult, error) {
	cancelled, err := control.cancelled(ctx)
	if err != nil {
		return executionResult{}, err
	}
	if cancelled {
		return executionResult{code: 130}, nil
	}
	jobCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	output := new(jobOutput)
	done := make(chan executionResult, 1)
	go func() { done <- run(jobCtx, output) }()
	ticker := time.NewTicker(350 * time.Millisecond)
	defer ticker.Stop()
	published := 0
	for {
		select {
		case <-ctx.Done():
			cancel()
			<-done
			return executionResult{}, ctx.Err()
		case result := <-done:
			return result, result.err
		case <-ticker.C:
			stop, err := control.cancelled(ctx)
			if err != nil || stop {
				cancel()
				result := <-done
				if err != nil {
					return executionResult{}, err
				}
				if result.err != nil {
					return executionResult{}, result.err
				}
				result.code = 130
				return result, nil
			}
			snapshot := output.snapshot()
			if len(snapshot) > published {
				if err := control.publish(ctx, snapshot); err != nil {
					cancel()
					<-done
					return executionResult{}, err
				}
				published = len(snapshot)
			}
		}
	}
}

// runSandbox runs the script with no host mounts, network, or Linux
// capabilities. The only writable filesystem is a size-limited tmpfs.
func runSandbox(ctx context.Context, image, id, script string, out *jobOutput) (result executionResult) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	name := "zeroloop-shell-" + id
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := exec.CommandContext(cleanup, "docker", "rm", "-f", "-v", name).Run(); err != nil {
			remaining, checkErr := exec.CommandContext(cleanup, "docker", "container", "ls", "--all", "--filter", "name=^/"+name+"$", "--format", "{{.ID}}").Output()
			if checkErr != nil || len(bytes.TrimSpace(remaining)) != 0 {
				result.err = errors.New("could not confirm removal of shell container")
			}
		}
	}()
	create := exec.CommandContext(ctx, "docker", "create", "--name", name, "--pull", "never", "--network", "none",
		"--read-only", "--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--user", "65534:65534",
		"--pids-limit", "64", "--memory", "128m", "--cpus", "0.5", "--log-driver", "none",
		"--tmpfs", "/tmp:rw,nosuid,nodev,noexec,size=16m,mode=1777", "--workdir", "/tmp",
		"--entrypoint", "/bin/sh", "-i", image, "-s")
	create.Stderr = out
	if err := create.Run(); err != nil {
		return executionResult{code: 125, output: out.snapshot()}
	}
	run := exec.CommandContext(ctx, "docker", "start", "-a", "-i", name)
	run.Stdin = strings.NewReader(script + "\n")
	run.Stdout, run.Stderr = out, out
	err := run.Run()
	code := 0
	var exit *exec.ExitError
	switch {
	case ctx.Err() != nil:
		code = 124
	case errors.As(err, &exit) && exit.ExitCode() >= 0:
		code = exit.ExitCode()
	case err != nil:
		code = 125
	}
	return executionResult{code: code, output: out.snapshot()}
}
