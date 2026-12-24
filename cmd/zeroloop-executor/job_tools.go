package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"

	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/executor/centerexecutor"
	"github.com/akzj/zeroloop/internal/executor/jobprocess"
)

type jobControl struct {
	client *http.Client
	origin string
	offer  centerexecutor.Offer
	key    *ecdh.PublicKey
}

func (c jobControl) call(ctx context.Context, action string, size int, env centersecret.Envelope, result any) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	body, err := json.Marshal(centerprotocol.JobOutputUpdate{DispatchID: c.offer.DispatchID, Size: size, Envelope: env})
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
	env, err := centersecret.SealEdge(centersecret.Scope{JobID: c.offer.JobID, Purpose: centersecret.Snapshot}, []byte(out), c.key)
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
	n := min(len(p), centerprotocol.MaxJobOutput-o.buf.Len())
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
}

// trackJob handles cancellation separately from task execution. The Executor
// acknowledges completion only after its child process has stopped.
func trackJob(ctx context.Context, control jobControl, run func(context.Context, *jobOutput) executionResult) (executionResult, error) {
	var cancellation <-chan struct{}
	if control.offer.Pushed == nil {
		cancelled, err := control.cancelled(ctx)
		if err != nil {
			return executionResult{}, err
		}
		if cancelled {
			return executionResult{code: 130}, nil
		}
	} else {
		cancellation = control.offer.Pushed.Cancelled
		select {
		case <-cancellation:
			return executionResult{code: 130}, nil
		default:
		}
		if !time.Now().Before(control.offer.Pushed.StartBy) {
			return executionResult{code: 125}, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return executionResult{}, err
	}
	jobCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	output := new(jobOutput)
	done := make(chan executionResult, 1)
	go func() { done <- run(jobCtx, output) }()
	ticker := time.NewTicker(350 * time.Millisecond)
	defer ticker.Stop()
	published := 0
	var lastSnapshot time.Time
	for {
		select {
		case <-ctx.Done():
			cancel()
			<-done
			return executionResult{}, ctx.Err()
		case result := <-done:
			return result, nil
		case <-cancellation:
			cancel()
			result := <-done
			result.code = 130
			return result, nil
		case <-ticker.C:
			if control.offer.Pushed == nil {
				stop, err := control.cancelled(ctx)
				if err != nil || stop {
					cancel()
					result := <-done
					if err != nil {
						return executionResult{}, err
					}
					result.code = 130
					return result, nil
				}
			}
			snapshot := output.snapshot()
			if len(snapshot) > published && time.Since(lastSnapshot) >= time.Second {
				lastSnapshot = time.Now()
				if err := control.publish(ctx, snapshot); err == nil {
					published = len(snapshot)
				}
			}
		}
	}
}

// runShell executes Bash in the Executor's host working directory.
func runShell(ctx context.Context, dir, script string, out *jobOutput) executionResult {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	run := exec.CommandContext(ctx, "/bin/bash", "--noprofile", "--norc", "-s")
	run.Dir = dir
	run.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + os.Getenv("HOME"), "LANG=C.UTF-8"}
	run.Stdin = strings.NewReader(script + "\n")
	run.Stdout, run.Stderr = out, out
	run.WaitDelay = time.Second
	jobprocess.Configure(run)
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
		fmt.Fprintln(out, err)
	}
	return executionResult{code: code, output: out.snapshot()}
}
