package workeragent

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"syscall"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/pkg/engine"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/openai/openai-go/v4"
)

type runFailure struct {
	code string
	err  error
}

func (e runFailure) Error() string       { return e.err.Error() }
func (e runFailure) Unwrap() error       { return e.err }
func (e runFailure) FailureCode() string { return e.code }

type modelFailure struct {
	code   string
	status int
	retry  bool
	delay  time.Duration
}

func classifyModelError(err error) modelFailure {
	var api *openai.Error
	var network net.Error
	switch {
	case errors.As(err, &api):
		f := modelFailure{status: api.StatusCode, code: centerprotocol.FailureModelRejected}
		switch api.StatusCode {
		case 408, 504:
			f.code, f.retry = centerprotocol.FailureModelTimeout, true
		case 429:
			f.code, f.retry = centerprotocol.FailureModelRate, true
		case 500, 502, 503:
			f.code, f.retry = centerprotocol.FailureModelUnavailable, true
		}
		if api.Response != nil {
			headers := api.Response.Header
			if headers.Get("x-should-retry") == "false" {
				f.retry = false
			}
			value := headers.Get("Retry-After")
			if seconds, err := strconv.ParseUint(value, 10, 63); err == nil {
				if seconds > 60 {
					f.retry = false
				} else {
					f.delay = time.Duration(seconds) * time.Second
				}
			} else if until, err := http.ParseTime(value); err == nil {
				f.delay = time.Until(until)
				if f.delay > time.Minute {
					f.retry = false
				}
			}
		}
		return f
	case errors.Is(err, context.Canceled):
		return modelFailure{code: "canceled"}
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &network) && network.Timeout():
		return modelFailure{code: centerprotocol.FailureModelTimeout, retry: true}
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF), errors.Is(err, syscall.ECONNRESET), errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, syscall.EPIPE):
		return modelFailure{code: centerprotocol.FailureModelUnavailable, retry: true}
	case errors.As(err, &network):
		return modelFailure{code: centerprotocol.FailureModelUnavailable}
	default:
		return modelFailure{code: centerprotocol.FailureModelOutput}
	}
}

// Retry only inference, before any output is accepted or tool is dispatched.
// The provider adapters populate Exchange.Request after preparing local history.
func (m *guardedModel) request(ctx context.Context, in engine.ModelInput) (engine.ModelOutput, error) {
	const defaultModelRetries = 5
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return engine.ModelOutput{}, err
		}
		start := time.Now()
		out, err := m.Model.Generate(ctx, in)
		sent := len(out.Exchange.Request) > 0
		out.Exchange = modelcontext.Exchange{}
		attrs := []any{"workspace_id", in.Agent.WorkspaceID, "agent_id", in.Agent.AgentID, "turn", in.Turn, "attempt", attempt, "duration_ms", time.Since(start).Milliseconds()}
		if in.History != nil {
			attrs = append(attrs, "input_through", in.History.Through())
		}
		if out.Usage != nil {
			attrs = append(attrs, "input_tokens", out.Usage.InputTokens, "output_tokens", out.Usage.OutputTokens)
		}
		var f modelFailure
		if err == nil {
			if err = m.validate(out); err == nil {
				slog.Info("model.response", append(attrs, "success", true)...)
				return out, nil
			}
			f.code = centerprotocol.FailureModelOutput
		} else {
			f = classifyModelError(err)
			if !sent {
				f = modelFailure{code: centerprotocol.FailureModelInput}
			}
			// Never persist the raw provider error or request.
			err = errors.New("model request failed")
		}
		retry := f.retry && attempt <= defaultModelRetries && ctx.Err() == nil
		attrs = append(attrs, "success", false, "code", f.code, "http_status", f.status, "retry", retry)
		if !retry {
			slog.Warn("model.response", attrs...)
			if ctx.Err() != nil {
				return engine.ModelOutput{}, ctx.Err()
			}
			return engine.ModelOutput{}, runFailure{f.code, err}
		}
		delay := max(f.delay, 250*time.Millisecond<<(attempt-1))
		slog.Warn("model.response", append(attrs, "retry_after_ms", delay.Milliseconds())...)
		select {
		case <-ctx.Done():
			return engine.ModelOutput{}, ctx.Err()
		case <-time.After(delay):
		}
	}
}
