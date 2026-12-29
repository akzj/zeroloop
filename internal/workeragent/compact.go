package workeragent

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/workeragent/compact"
	"github.com/akzj/zeroloop/internal/workeragent/openairesponses"
	"github.com/akzj/zeroloop/pkg/engine"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/akzj/zeroloop/protocol"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/responses"
)

const compactCooldown = 5 * time.Minute

func autoCompact(cfg Config, client openairesponses.Client, agent *openairesponses.Model) engine.UpdateContext {
	timeout := cfg.CompactTimeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	// Runs for one Agent are serialized by the engine. Different Agents share this hook.
	var mu sync.Mutex
	next := make(map[protocol.AgentRef]time.Time)
	return func(parent context.Context, in engine.ModelInput, usage *modelcontext.Usage, apply func(string, []history.Seq) error) {
		if !in.ManualCompact {
			if cfg.AutoCompactLimit <= 0 || usage.TotalTokens < cfg.AutoCompactLimit {
				return
			}
			mu.Lock()
			skip := time.Now().Before(next[in.Agent])
			mu.Unlock()
			if skip {
				return
			}
		}
		started := time.Now()
		ctx, cancel := context.WithTimeout(parent, timeout)
		defer cancel()
		log := slog.With("workspace_id", in.Agent.WorkspaceID, "agent_id", in.Agent.AgentID, "manual", in.ManualCompact)
		run := &responsesCompleter{ref: in.Agent,
			client: client, model: cfg.Model, effort: responses.ReasoningEffort(cfg.ReasoningEffort),
			log: log, phase: "history", phaseTimeout: timeout / 2,
		}
		input := compact.Input{
			PreviousSummary: in.ContextSummary, LastModelInputThrough: in.LastModelInputThrough,
			Completer: run, TotalTokens: usage.TotalTokens,
		}
		in.History = intentHistoryView(in.History, cfg.IntentEnabled)
		input.RequestIntent = func(ctx context.Context, instruction string, limit int) (string, error) {
			run.phase = "intent"
			ctx, stop := context.WithTimeout(ctx, run.phaseTimeout)
			defer stop()
			fork := in
			fork.History = imageHistory{in.History, cfg.Images, in.Agent, in.LastModelInputThrough}
			items, err := agent.IntentInput(ctx, fork)
			if err != nil {
				return "", err
			}
			return run.complete(ctx, instruction, responses.ResponseNewParamsInputUnion{OfInputItemList: items}, limit, nil)
		}
		engine.SetCompacting(ctx, true)
		entries, err := in.History.ReadAfter(ctx, 0)
		var result compact.Result
		if err == nil {
			input.Entries = entries
			run.phase = "prepare"
			result, err = compact.Compact(ctx, input)
		}
		if err == nil {
			run.phase = "apply"
			if err = ctx.Err(); err == nil {
				err = apply(result.Summary, result.Remove)
			}
		}
		if parent.Err() != nil {
			return
		}
		now := time.Now()
		elapsed := now.Sub(started).Milliseconds()
		mu.Lock()
		for ref, until := range next {
			if !now.Before(until) {
				delete(next, ref)
			}
		}
		if err != nil {
			next[in.Agent] = now.Add(compactCooldown)
		} else {
			delete(next, in.Agent)
		}
		mu.Unlock()
		outcome := run.report(cfg, in, started, elapsed, input, result, err)
		if in.ManualCompact && cfg.OnStateChange != nil && parent.Err() == nil {
			cfg.OnStateChange(protocol.AgentStateChange{AgentRef: in.Agent, State: protocol.AgentRunning, CompactResult: outcome})
		}
	}
}

func (run *responsesCompleter) report(cfg Config, in engine.ModelInput, started time.Time, elapsed int64, input compact.Input, result compact.Result, err error) string {
	outcome := "compacted"
	dev := cfg.DevCompactDumps && cfg.StateDir != "" && cfg.WorkspaceKeys == nil
	root := filepath.Join(cfg.StateDir, "compact")
	var dumpErr error
	log := run.log.With("duration_ms", elapsed, "context_tokens", input.TotalTokens, "entries", len(input.Entries))
	switch {
	case errors.Is(err, compact.ErrNothingToCompact):
		outcome = "empty"
		log.Info("compact.empty", "phase", run.phase, "cooldown_ms", compactCooldown.Milliseconds())
	case err != nil:
		outcome = "failed"
		f := classifyModelError(err)
		if run.phase == "selection" && errors.Is(err, compact.ErrIncomplete) {
			f.code = selectionFailure(err)
		}
		if run.phase == "history" || run.phase == "apply" {
			f.code = "state_error"
		}
		if errors.Is(err, errImage) {
			f.code = "message_unavailable"
		}
		if errors.Is(err, context.DeadlineExceeded) {
			f.code = "timeout"
		}
		log.Warn("compact.failed", "phase", run.phase, "code", f.code, "http_status", f.status, "cooldown_ms", compactCooldown.Milliseconds())
		if dev {
			dumpErr = compact.DumpFailure(root, in.Agent, in.ManualCompact, started.UTC(), input, compact.Failure{Phase: run.phase, Code: f.code, HTTPStatus: f.status, DurationMS: elapsed})
		}
	default:
		log.Info("compact.applied", "removed", len(result.Remove), "remaining", len(input.Entries)-len(result.Remove), "summary_bytes", len(result.Summary))
		if dev {
			dumpErr = compact.DumpApplied(root, in.Agent, in.ManualCompact, started.UTC(), input, result)
		}
	}
	if dumpErr != nil {
		log.Warn("compact.dump_failed")
	}
	return outcome
}

type responsesCompleter struct {
	ref          protocol.AgentRef
	client       openairesponses.Client
	model        string
	effort       responses.ReasoningEffort
	log          *slog.Logger
	phase        string
	phaseTimeout time.Duration
}

func (c *responsesCompleter) Complete(ctx context.Context, system, user string, maxTokens int, accept func(string) error) error {
	c.phase = "selection"
	ctx, cancel := context.WithTimeout(ctx, c.phaseTimeout)
	defer cancel()
	_, err := c.complete(ctx, system, responses.ResponseNewParamsInputUnion{OfString: openai.String(user)}, maxTokens, accept)
	return err
}

func (c *responsesCompleter) complete(ctx context.Context, system string, input responses.ResponseNewParamsInputUnion, maxTokens int, accept func(string) error) (string, error) {
	params := responses.ResponseNewParams{
		Model: c.model, Instructions: openai.String(system), Input: input, MaxOutputTokens: openai.Int(int64(maxTokens)),
		Reasoning: responses.ReasoningParam{Effort: c.effort}, Store: openai.Bool(false),
	}
	// Retry only this phase. Never repeat a completed intent or the checkpoint update.
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		start := time.Now()
		r, err := c.client.New(withAttempt(ctx, c.ref, c.phase, attempt), params)
		log := c.log.With("phase", c.phase, "attempt", attempt, "duration_ms", time.Since(start).Milliseconds())
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err == nil {
			if r != nil {
				log.Info("compact.response", "completed", r.Status == "completed", "input_tokens", r.Usage.InputTokens, "output_tokens", r.Usage.OutputTokens)
			}
			if r == nil || r.Status != "completed" || strings.TrimSpace(r.OutputText()) == "" {
				err = compact.ErrIncomplete
			} else {
				text := r.OutputText()
				if accept == nil {
					return text, nil
				}
				if err = accept(text); err == nil {
					return text, nil
				}
			}
		}
		f := classifyModelError(err)
		if accept != nil && errors.Is(err, compact.ErrIncomplete) {
			f.retry = true
			f.code = selectionFailure(err)
			params.Instructions = openai.String(system + "\n上次选择未通过校验（" + f.code + "）。重新生成完整 JSON，只使用 allowed_ids 中不重复的字符串。")
		}
		if !f.retry || attempt > defaultModelRetries {
			return "", err
		}
		delay := max(f.delay, 250*time.Millisecond<<(attempt-1))
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= delay {
			return "", err
		}
		log.Warn("compact.retry", "code", f.code, "http_status", f.status, "retry_after_ms", delay.Milliseconds())
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(delay):
		}
	}
}

// Only record fixed categories. Model output may contain private history.
func selectionFailure(err error) string {
	switch {
	case errors.Is(err, compact.ErrPlanFormat):
		return "selection_format"
	case errors.Is(err, compact.ErrDisallowedID):
		return "selection_disallowed_id"
	case errors.Is(err, compact.ErrDuplicateID):
		return "selection_duplicate_id"
	default:
		return "selection_incomplete"
	}
}
