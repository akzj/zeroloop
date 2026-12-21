package workeragent

import (
	"context"
	"errors"
	"log"
	"strings"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/compact"
	"github.com/akzj/zeroloop/history"
	"github.com/akzj/zeroloop/modelcontext"
	"github.com/akzj/zeroloop/openairesponses"
	"github.com/openai/openai-go/v4"
	"github.com/openai/openai-go/v4/responses"
)

func autoCompact(cfg Config, client openairesponses.Client) zeroloop.UpdateContext {
	compactor := compact.NewIGC()
	completer := responsesCompleter{client: client, model: cfg.Model, effort: responses.ReasoningEffort(cfg.ReasoningEffort)}
	return func(ctx context.Context, in zeroloop.ModelInput, usage *modelcontext.Usage, apply func(string, history.Seq) error) {
		if usage.TotalTokens < cfg.AutoCompactLimit {
			return
		}
		ctx, cancel := context.WithTimeout(ctx, cfg.Timeout/2)
		defer cancel()
		entries, err := modelcontext.ReadActive(ctx, in.History, in.ContextFrom)
		if err != nil {
			log.Print("Worker could not read active context for compaction")
			return
		}
		zeroloop.SetCompacting(ctx, true)
		result, err := compactor.Compact(ctx, compact.Input{
			PreviousSummary: in.ContextSummary, Entries: entries, Completer: completer, KeepRecentTurns: 1,
		})
		if err != nil {
			if !errors.Is(err, compact.ErrNothingToCompact) {
				log.Print("Worker context compaction failed")
			}
			return
		}
		if err := apply(result.Summary, result.ContextFrom); err != nil {
			log.Print("Worker could not apply compacted context")
		}
	}
}

type responsesCompleter struct {
	client openairesponses.Client
	model  string
	effort responses.ReasoningEffort
}

func (c responsesCompleter) Complete(ctx context.Context, system, user string, maxTokens int) (string, error) {
	r, err := c.client.New(ctx, responses.ResponseNewParams{
		Model: c.model, Instructions: openai.String(system),
		Input:           responses.ResponseNewParamsInputUnion{OfString: openai.String(user)},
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
