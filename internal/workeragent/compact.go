package workeragent

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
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
	return providerCompactHook(cfg, client, agent, nil)
}
func providerCompactHook(cfg Config, client openairesponses.Client, agent *openairesponses.Model, flash *dsModel) engine.UpdateContext {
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
		run := &compactRun{ref: in.Agent,
			client: client, flash: flash, model: cfg.Model, effort: responses.ReasoningEffort(cfg.ReasoningEffort),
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
			if flash != nil {
				messages, _, err := flash.replay(ctx, fork, false)
				if err != nil {
					return "", err
				}
				return run.complete(ctx, instruction, compactInput{messages: messages}, limit, nil)
			}
			items, err := agent.IntentInput(ctx, fork)
			if err != nil {
				return "", err
			}
			return run.complete(ctx, instruction, compactInput{responses: responses.ResponseNewParamsInputUnion{OfInputItemList: items}}, limit, nil)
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

func (run *compactRun) report(cfg Config, in engine.ModelInput, started time.Time, elapsed int64, input compact.Input, result compact.Result, err error) string {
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
			dumpErr = compact.DumpFailure(root, in.Agent, in.ManualCompact, started.UTC(), input, compact.Failure{Rejections: run.rejections, Phase: run.phase, Code: f.code, HTTPStatus: f.status, DurationMS: elapsed})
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

type compactInput struct {
	messages  []dsMessage
	responses responses.ResponseNewParamsInputUnion
}
type compactRun struct {
	flash        *dsModel
	ref          protocol.AgentRef
	client       openairesponses.Client
	model        string
	effort       responses.ReasoningEffort
	log          *slog.Logger
	phase        string
	phaseTimeout time.Duration
	rejections   []compact.Rejection
}

func (c *compactRun) Complete(ctx context.Context, system, user string, maxTokens int, accept func(string) error) error {
	c.phase = "selection"
	ctx, cancel := context.WithTimeout(ctx, c.phaseTimeout)
	defer cancel()
	input := compactInput{responses: responses.ResponseNewParamsInputUnion{OfString: openai.String(user)}}
	if c.flash != nil {
		input.messages = []dsMessage{dsUser(user)}
	}
	_, err := c.complete(ctx, system, input, maxTokens, accept)
	return err
}

func (c *compactRun) complete(ctx context.Context, system string, input compactInput, maxTokens int, accept func(string) error) (string, error) {
	params := responses.ResponseNewParams{
		Model: c.model, Instructions: openai.String(system), Input: input.responses, MaxOutputTokens: openai.Int(int64(maxTokens)),
		Reasoning: responses.ReasoningParam{Effort: c.effort}, Store: openai.Bool(false),
	}
	// Retry only this phase. Never repeat a completed intent or the checkpoint update.
	for attempt := 1; ; attempt++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		start := time.Now()
		text, err := c.request(withAttempt(ctx, c.ref, c.phase, attempt), params, input.messages)
		log := c.log.With("phase", c.phase, "attempt", attempt, "duration_ms", time.Since(start).Milliseconds())
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if err == nil {
			if strings.TrimSpace(text) == "" {
				err = compact.ErrIncomplete
			} else {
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
			feedback := c.rejection(attempt, err, text)
			log.Warn("compact.rejected", "rejection", feedback)
			params.Instructions = openai.String(system + correction(feedback))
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

func (c *compactRun) rejection(attempt int, err error, text string) compact.Rejection {
	r := compact.Rejection{Attempt: attempt, Code: selectionFailure(err)}
	var selection *compact.SelectionError
	if errors.As(err, &selection) {
		r.Allowed, r.Invalid, r.Duplicates = selection.Allowed, selection.Invalid, selection.Duplicates
	}
	if text != "" {
		r.Digest = fmt.Sprintf("%x", sha256.Sum256([]byte(text)))
		for _, prev := range c.rejections {
			if prev.Digest == r.Digest {
				r.RepeatOf = prev.Attempt
				break
			}
		}
	}
	c.rejections = append(c.rejections, r)
	return r
}

func correction(r compact.Rejection) string {
	// A fresh marker distinguishes corrections across independent compaction runs too.
	hint := fmt.Sprintf("\n第 %d 次选择（请求标识 %s）。上次校验失败：%s。", r.Attempt+1, rand.Text(), r.Code)
	if r.Allowed > 0 {
		hint += fmt.Sprintf("allowed_ids 共 %d 项。", r.Allowed)
	}
	if len(r.Invalid) > 0 {
		hint += fmt.Sprintf("以下 ID 不允许移除：%q。", r.Invalid)
	}
	if len(r.Duplicates) > 0 {
		hint += fmt.Sprintf("以下 ID 重复：%q。", r.Duplicates)
	}
	if r.RepeatOf > 0 {
		hint += fmt.Sprintf("上次输出与第 %d 次完全相同，请重新核对。", r.RepeatOf)
	}
	return hint + "仅从 allowed_ids 逐个复制确定要移除的顶层字符串 ID，不补齐编号，不确定的块保留。每个 ID 只列一次。重新生成完整 JSON。"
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

func (c *compactRun) request(ctx context.Context, params responses.ResponseNewParams, messages []dsMessage) (string, error) {
	if c.flash != nil {
		// Compaction asks for bounded structured text only. No tools or reasoning replay.
		r, err := c.flash.call(ctx, dsRequest{Model: c.model, MaxTokens: params.MaxOutputTokens.Value, System: params.Instructions.Value, Messages: messages, Thinking: map[string]string{"type": "disabled"}})
		if err != nil {
			return "", err
		}
		if len(r.Content) != 1 || r.Content[0].Type != "text" {
			return "", compact.ErrIncomplete
		}
		return r.Content[0].Text, nil
	}
	r, err := c.client.New(ctx, params)
	if err != nil {
		return "", err
	}
	if r == nil {
		return "", compact.ErrIncomplete
	}
	c.log.Info("compact.response", "phase", c.phase, "completed", r.Status == "completed", "input_tokens", r.Usage.InputTokens, "output_tokens", r.Usage.OutputTokens)
	if r.Status != "completed" {
		return r.OutputText(), compact.ErrIncomplete
	}
	return r.OutputText(), nil
}
