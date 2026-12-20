package workerhub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/remoteexec"
	"github.com/akzj/zeroloop/internal/servicehttp"
)

// Connect runs a single task at a time. Network failures never trigger task
// re-execution; after a failed report the hub will expire the assignment.
func Connect(ctx context.Context, base, id, tokenEnv, caFile string, registry remoteexec.Registry, log io.Writer) error {
	u, err := servicehttp.HTTPS(base)
	if err != nil {
		return err
	}
	if !remoteexec.ValidTask(id) || strings.TrimRight(u.Path, "/") != "" {
		return fmt.Errorf("connect requires a valid worker id and HTTPS origin without path")
	}
	token, err := servicehttp.Token(tokenEnv)
	if err != nil {
		return err
	}
	client, err := servicehttp.Client(20*time.Second, caFile)
	if err != nil {
		return err
	}
	defer client.CloseIdleConnections()
	return connect(ctx, client, strings.TrimRight(u.String(), "/")+"/v1/workers/"+id, token, registry, log)
}

func connect(ctx context.Context, client *http.Client, base, token string, registry remoteexec.Registry, log io.Writer) error {
	for ctx.Err() == nil {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/claim", nil)
		if err != nil {
			return err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			fmt.Fprintln(log, "worker claim unavailable; retrying")
			if !pause(ctx) {
				break
			}
			continue
		}
		switch res.StatusCode {
		case http.StatusUnauthorized:
			res.Body.Close()
			return fmt.Errorf("worker identity not authorized by hub")
		case http.StatusNoContent:
			res.Body.Close()
			continue
		case http.StatusOK:
		case http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			res.Body.Close()
			fmt.Fprintln(log, "worker claim unavailable; retrying")
			if !pause(ctx) {
				return ctx.Err()
			}
			continue
		default:
			code := res.StatusCode
			res.Body.Close()
			return fmt.Errorf("worker claim returned HTTP %d", code)
		}
		var a Assignment
		err = servicehttp.Decode(res.Body, 4096, &a)
		res.Body.Close()
		if err != nil || a.ID == "" || !remoteexec.ValidTask(a.Task) || a.Deadline.IsZero() {
			return fmt.Errorf("invalid hub assignment")
		}
		if !time.Now().Before(a.Deadline) {
			continue
		}
		taskCtx, cancel := context.WithDeadline(ctx, a.Deadline)
		result := registry.Run(taskCtx, a.Task)
		cancel()
		body, _ := json.Marshal(completion{ID: a.ID, Result: result})
		post, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/result", bytes.NewReader(body))
		if err != nil {
			return err
		}
		post.Header.Set("Authorization", "Bearer "+token)
		post.Header.Set("Content-Type", "application/json")
		report, err := client.Do(post)
		if err != nil {
			fmt.Fprintln(log, "could not report worker result; task will not be retried")
			continue
		}
		report.Body.Close()
		if report.StatusCode == http.StatusUnauthorized {
			return fmt.Errorf("worker result not authorized by hub")
		}
		if report.StatusCode != http.StatusNoContent {
			fmt.Fprintf(log, "worker report returned HTTP %d; task will not be retried\n", report.StatusCode)
		}
	}
	return ctx.Err()
}

func pause(ctx context.Context) bool {
	t := time.NewTimer(2 * time.Second)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
