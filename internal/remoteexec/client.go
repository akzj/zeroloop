package remoteexec

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"time"

	"github.com/akzj/zeroloop/internal/jobprocess"
)

type Client struct {
	target, ssh string
	timeout     time.Duration
}

func NewClient(target string, timeout time.Duration) (*Client, error) {
	if !identifier.MatchString(target) || timeout <= 0 {
		return nil, fmt.Errorf("worker requires an SSH config alias and positive timeout")
	}
	ssh, err := exec.LookPath("ssh")
	if err != nil {
		return nil, fmt.Errorf("find OpenSSH client: %w", err)
	}
	return &Client{target: target, ssh: ssh, timeout: timeout}, nil
}

// Run does not retry or fall back to local execution. After transport failure,
// the operator cannot assume whether the task completed remotely.
func (c *Client) Run(ctx context.Context, task string) Result {
	if !ValidTask(task) {
		return Result{Error: "invalid worker task id"}
	}
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, c.ssh, "-T", "-o", "BatchMode=yes", "-o", "StrictHostKeyChecking=yes", "-o", "ClearAllForwardings=yes", "-o", "ForwardAgent=no", "-o", "ControlMaster=no", "-o", "ControlPath=none", "-o", "ConnectTimeout=5", "-o", "ServerAliveInterval=5", "-o", "ServerAliveCountMax=2", "--", c.target, Command)
	jobprocess.Configure(cmd)
	cmd.WaitDelay = time.Second
	raw, _ := json.Marshal(request{Version: version, Task: task})
	cmd.Stdin = bytes.NewReader(raw)
	out := &capture{limit: maxResponse}
	cmd.Stdout = out
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return Result{Error: "SSH worker request canceled or timed out; remote outcome unknown"}
		}
		return Result{Error: fmt.Sprintf("SSH worker request failed (%v); remote outcome unknown", err)}
	}
	var res Result
	if out.truncated || decode(bytes.NewReader(out.data.Bytes()), maxResponse, &res) != nil || res.Version != version ||
		(res.Error == "" && res.ExitCode == nil) || (res.Error != "" && res.ExitCode != nil) || (res.ExitCode != nil && (*res.ExitCode < 0 || *res.ExitCode > 255)) {
		return Result{Error: "invalid SSH worker response; remote outcome unknown"}
	}
	return res
}
