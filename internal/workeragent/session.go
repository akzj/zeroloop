// Package workeragent hosts the shared inference engine in the Worker process.
// The development transport is a trusted local stdin/stdout pipe, not a service.
package workeragent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strings"
	"time"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/jsonstore"
	"github.com/akzj/zeroloop/wakequeue"
)

const maxLine = 48 << 10
const maxTurns = 64

var idPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$`)

type turn struct {
	zeroloop.AgentRef
	Text string `json:"text"`
}

type answer struct {
	zeroloop.AgentRef
	Text string `json:"text"`
}

type noTools struct{}

func (noTools) Handle(_ context.Context, _ zeroloop.AgentRef, out zeroloop.Delivery) error {
	if out.Message.Kind != zeroloop.AssistantMessage {
		return errors.New("only assistant text may be delivered")
	}
	return nil
}

// Run drives one turn at a time through the shared Engine. Lines are keyed by
// (workspace_id, agent_id) and history is retained in memory until EOF. Failures
// stop the stream, so an abandoned turn can never be mistaken for a later reply.
func Run(ctx context.Context, c Config, in io.Reader, out io.Writer) (err error) {
	model, closeModel, err := directModel(c)
	if err != nil {
		return err
	}
	defer closeModel()
	modelGuard := &guardedModel{Model: model}
	st := jsonstore.NewMemory()
	eng, err := zeroloop.New(ctx, zeroloop.Options{Model: modelGuard, Handler: noTools{}, Store: st, Mailbox: st, Wakeups: wakequeue.New()})
	if err != nil {
		return errors.New("could not initialize inference engine")
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if e := eng.Close(closeCtx); e != nil && err == nil {
			err = errors.New("could not stop inference engine")
		}
	}()
	scan := bufio.NewScanner(in)
	scan.Buffer(make([]byte, 4096), maxLine)
	enc := json.NewEncoder(out)
	for n := 1; scan.Scan(); n++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if n > maxTurns {
			return errors.New("local inference turn limit reached")
		}
		var req turn
		if err := servicehttp.Decode(bytes.NewReader(scan.Bytes()), maxLine, &req); err != nil ||
			!idPattern.MatchString(string(req.WorkspaceID)) || !idPattern.MatchString(string(req.AgentID)) ||
			strings.TrimSpace(req.Text) == "" || len(req.Text) > 8<<10 {
			return fmt.Errorf("line %d: expected workspace_id, agent_id and non-empty text up to 8 KiB", n)
		}
		modelGuard.calls.Store(0)
		turnCtx, cancel := context.WithTimeout(ctx, c.Timeout)
		text, err := reply(turnCtx, eng, st, req, n)
		cancel()
		if err != nil {
			return fmt.Errorf("line %d: %w", n, err)
		}
		if enc.Encode(answer{req.AgentRef, text}) != nil {
			return errors.New("could not write inference reply")
		}
	}
	if scan.Err() != nil {
		return errors.New("could not read inference request or line exceeds size limit")
	}
	return ctx.Err()
}

func reply(ctx context.Context, eng zeroloop.Engine, st *jsonstore.Store, req turn, n int) (string, error) {
	ref := req.AgentRef
	if err := eng.CreateWorkspace(ctx, ref.WorkspaceID); err != nil && !errors.Is(err, zeroloop.ErrExists) {
		return "", errors.New("could not create workspace")
	}
	if err := eng.CreateAgent(ctx, ref); err != nil && !errors.Is(err, zeroloop.ErrExists) {
		return "", errors.New("could not create agent")
	}
	before, err := st.Load(ctx, ref)
	if err != nil {
		return "", errors.New("could not read agent checkpoint")
	}
	payload, _ := json.Marshal(req.Text)
	if _, err := eng.Post(ctx, ref, zeroloop.Event{ID: fmt.Sprint(n), Kind: zeroloop.UserMessage, Payload: payload}); err != nil {
		return "", errors.New("could not post user message")
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		status, err := eng.Status(ctx, ref)
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err != nil || status.Failure != "" || status.State == zeroloop.Stopped {
			return "", errors.New("inference turn failed")
		}
		if status.State == zeroloop.Waiting && status.Pending == 0 {
			after, err := st.Load(ctx, ref)
			if err != nil {
				return "", errors.New("could not read completed checkpoint")
			}
			entries, err := st.ReadHistory(ctx, ref, before.Checkpoint.HistoryThrough, after.Checkpoint.HistoryThrough)
			if err != nil {
				return "", errors.New("could not read completed reply")
			}
			var text []string
			for _, entry := range entries {
				if entry.Kind == zeroloop.AssistantMessage {
					var chunk string
					if json.Unmarshal(entry.Payload, &chunk) != nil {
						return "", errors.New("invalid model reply")
					}
					text = append(text, chunk)
				}
			}
			if joined := strings.Join(text, "\n"); strings.TrimSpace(joined) != "" {
				return joined, nil
			}
			return "", errors.New("model returned no text")
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-ticker.C:
		}
	}
}
