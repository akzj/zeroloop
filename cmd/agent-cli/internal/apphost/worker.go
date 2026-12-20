package apphost

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/bashrunner"
	"github.com/akzj/zeroloop/internal/remoteexec"
)

func (a *App) RemoteWorkerEnabled() bool { return len(a.workerTasks) > 0 }

func executionBackend(opt Options) (agentcli.Executor, []string, error) {
	if opt.WorkerHub != nil {
		if opt.WorkerTarget != "" || len(opt.WorkerTasks) != 0 {
			return nil, nil, fmt.Errorf("outbound worker hub and SSH worker mode cannot be combined")
		}
		tasks := opt.WorkerHub.Tasks()
		allowed := make(map[string]bool, len(tasks))
		for _, id := range tasks {
			allowed[id] = true
		}
		return workerExecutor{run: opt.WorkerHub.Run, allowed: allowed, timeout: opt.BashTimeout}, tasks, nil
	}
	if opt.WorkerTarget == "" && len(opt.WorkerTasks) == 0 {
		exec, err := bashrunner.New(opt.Dir, opt.BashTimeout, 64*1024)
		return exec, nil, err
	}
	if opt.WorkerTarget == "" || len(opt.WorkerTasks) == 0 || len(opt.WorkerTasks) > 128 {
		return nil, nil, fmt.Errorf("worker mode requires -worker-target and 1–128 -worker-tasks")
	}
	allowed := make(map[string]bool, len(opt.WorkerTasks))
	tasks := make([]string, 0, len(opt.WorkerTasks))
	for _, id := range opt.WorkerTasks {
		id = strings.TrimSpace(id)
		if !remoteexec.ValidTask(id) || allowed[id] {
			return nil, nil, fmt.Errorf("invalid or duplicate worker task id %q", id)
		}
		allowed[id] = true
		tasks = append(tasks, id)
	}
	client, err := remoteexec.NewClient(opt.WorkerTarget, opt.BashTimeout)
	if err != nil {
		return nil, nil, err
	}
	return workerExecutor{run: client.Run, allowed: allowed, timeout: opt.BashTimeout}, tasks, nil
}

type workerExecutor struct {
	run     func(context.Context, string) remoteexec.Result
	timeout time.Duration
	allowed map[string]bool
}

func (e workerExecutor) Execute(ctx context.Context, req agentcli.BashRequest) agentcli.BashResult {
	waiter, err := e.Start(ctx, req, io.Discard, io.Discard)
	if err != nil {
		return agentcli.BashResult{Error: err.Error()}
	}
	return waiter.Wait()
}

func (e workerExecutor) Start(ctx context.Context, req agentcli.BashRequest, stdout, stderr io.Writer) (agentcli.Waiter, error) {
	if !e.allowed[req.Command] {
		return nil, fmt.Errorf("task is not enabled on this host")
	}
	done := make(chan agentcli.BashResult, 1)
	go func() {
		runCtx, cancel := context.WithTimeout(ctx, e.timeout)
		defer cancel()
		res := e.run(runCtx, req.Command)
		_, _ = io.WriteString(stdout, res.Stdout)
		_, _ = io.WriteString(stderr, res.Stderr)
		done <- agentcli.BashResult{Stdout: res.Stdout, Stderr: res.Stderr, ExitCode: res.ExitCode, Error: res.Error, Truncated: res.Truncated}
	}()
	return workerWaiter(done), nil
}

type workerWaiter <-chan agentcli.BashResult

func (w workerWaiter) Wait() agentcli.BashResult { return <-w }
