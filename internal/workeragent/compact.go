package workeragent

import (
	"context"
	"errors"
	"log"
	"path/filepath"
	"strings"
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

func autoCompact(cfg Config, client openairesponses.Client, agent *openairesponses.Model) engine.UpdateContext {
	completer := responsesCompleter{client: client, model: cfg.Model, effort: responses.ReasoningEffort(cfg.ReasoningEffort)}
	return func(ctx context.Context, in engine.ModelInput, usage *modelcontext.Usage, apply func(string, []history.Seq) error) {
		if !in.ManualCompact && (cfg.AutoCompactLimit <= 0 || usage.TotalTokens < cfg.AutoCompactLimit) {
			return
		}
		outcome := "failed"
		if in.ManualCompact && cfg.OnStateChange != nil {
			parent := ctx
			defer func() {
				if parent.Err() == nil {
					cfg.OnStateChange(protocol.AgentStateChange{AgentRef: in.Agent, State: protocol.AgentRunning, CompactResult: outcome})
				}
			}()
		}
		ctx, cancel := context.WithTimeout(ctx, cfg.Timeout/2)
		defer cancel()
		entries, err := in.History.ReadAfter(ctx, 0)
		if err != nil {
			log.Print("Worker could not read active context for compaction")
			return
		}
		engine.SetCompacting(ctx, true)
		started := time.Now().UTC()
		input := compact.Input{
			RequestIntent: func(ctx context.Context, instruction string, limit int) (string, error) {
				fork := in
				fork.History = imageHistory{in.History, cfg.Images, in.Agent, in.LastModelInputThrough}
				items, err := agent.IntentInput(ctx, fork)
				if err != nil {
					return "", err
				}
				return completer.complete(ctx, instruction, responses.ResponseNewParamsInputUnion{OfInputItemList: items}, limit)
			},
			PreviousSummary: in.ContextSummary, LastModelInputThrough: in.LastModelInputThrough,
			Entries: entries, Completer: completer, TotalTokens: usage.TotalTokens,
		}
		result, err := compact.Compact(ctx, input)
		if err != nil {
			if errors.Is(err, compact.ErrNothingToCompact) {
				outcome = "empty"
			} else {
				log.Print("Worker context compaction failed")
			}
			return
		}
		if err := apply(result.Summary, result.Remove); err != nil {
			log.Print("Worker could not apply compacted context")
			return
		}
		outcome = "compacted"
		// Only dump committed changes; a debug I/O failure must not change the outcome.
		if cfg.DevCompactDumps && cfg.StateDir != "" && cfg.WorkspaceKeys == nil {
			if err := compact.DumpApplied(filepath.Join(cfg.StateDir, "compact"), in.Agent, in.ManualCompact, started, input, result); err != nil {
				log.Print("Worker could not write dev compaction snapshots")
			}
		}
	}
}

type responsesCompleter struct {
	client openairesponses.Client
	model  string
	effort responses.ReasoningEffort
}

func (c responsesCompleter) Complete(ctx context.Context, system, user string, maxTokens int) (string, error) {
	return c.complete(ctx, system, responses.ResponseNewParamsInputUnion{OfString: openai.String(user)}, maxTokens)
}

func (c responsesCompleter) complete(ctx context.Context, system string, input responses.ResponseNewParamsInputUnion, maxTokens int) (string, error) {
	r, err := c.client.New(ctx, responses.ResponseNewParams{
		Model: c.model, Instructions: openai.String(system),
		Input:           input,
		MaxOutputTokens: openai.Int(int64(maxTokens)),
		Reasoning:       responses.ReasoningParam{Effort: c.effort},
		Store:           openai.Bool(false),
	})
	if err != nil {
		return "", err
	}
	if r == nil || r.Status != "completed" {
		return "", compact.ErrIncomplete
	}
	text := r.OutputText()
	if strings.TrimSpace(text) == "" {
		return "", compact.ErrIncomplete
	}
	return text, nil
}
