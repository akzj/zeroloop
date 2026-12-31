// Package modelcontext defines the boundary between the engine and LLM adapters.
package modelcontext

import (
	"context"
	"encoding/json"
	"time"

	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/protocol"
)

// History is a read-only view fixed to the history committed before this model call.
// Adapters can load a complete view or only the suffix after a continuation cursor.
type History interface {
	Through() history.Seq
	ReadAfter(context.Context, history.Seq) ([]history.Entry, error)
}

type snapshot struct {
	reader  history.Reader
	agent   protocol.AgentRef
	through history.Seq
	removed map[history.Seq]struct{}
}

func Snapshot(reader history.Reader, agent protocol.AgentRef, through history.Seq, remove []history.Seq) History {
	s := snapshot{reader: reader, agent: agent, through: through}
	if len(remove) != 0 {
		s.removed = make(map[history.Seq]struct{}, len(remove))
		for _, seq := range remove {
			s.removed[seq] = struct{}{}
		}
	}
	return s
}

func (s snapshot) Through() history.Seq { return s.through }
func (s snapshot) ReadAfter(ctx context.Context, after history.Seq) ([]history.Entry, error) {
	if after >= s.through {
		return nil, ctx.Err()
	}
	if reader, ok := s.reader.(interface {
		ReadActiveHistory(context.Context, protocol.AgentRef, history.Seq, history.Seq, map[history.Seq]struct{}) ([]history.Entry, error)
	}); ok && len(s.removed) > 0 {
		return reader.ReadActiveHistory(ctx, s.agent, after, s.through, s.removed)
	}
	entries, err := s.reader.ReadHistory(ctx, s.agent, after, s.through)
	if err != nil || len(s.removed) == 0 {
		return entries, err
	}
	active := make([]history.Entry, 0, len(entries))
	for _, entry := range entries {
		if _, omit := s.removed[entry.Seq]; !omit {
			active = append(active, entry)
		}
	}
	return active, nil
}

type Input struct {
	// BranchCheck is set only during a first-input preflight, never sent to a model.
	BranchCheck   func(error) `json:"-"`
	RecoveryProbe bool        // one inference only after a persistent backoff
	// ManualCompact bypasses the automatic threshold in the context update hook.
	ManualCompact bool
	// Turn is the one-based inference number in this activation, for diagnostics only.
	Turn       uint64
	Agent      protocol.AgentRef
	History    History
	ModelState json.RawMessage
	// ContextSummary is working memory prepended to the filtered History.
	ContextSummary        string
	ContextNotes          string // Frozen host notes, kept separate from model-generated summaries.
	LastModelInputThrough history.Seq
}

// WorkingMemory is the stable prefix of the local conversation view.
func (in Input) WorkingMemory() string {
	if in.ContextNotes == "" {
		return in.ContextSummary
	}
	if in.ContextSummary == "" {
		return in.ContextNotes
	}
	return in.ContextSummary + "\n\n" + in.ContextNotes
}

// Exchange is the provider request/response pair for debugging. Adapters should
// fill Request before the network call and Response after it, including when
// returning an error after the request was built.
type Exchange struct {
	Request  json.RawMessage
	Response json.RawMessage
}

// ContextLimits captures route-specific limits when the requested model ID
// does not uniquely identify a catalog entry. Zero means unspecified.
type ContextLimits struct {
	Window      int64 `json:"window"`
	AutoCompact int64 `json:"auto_compact"`
}

// Usage is provider-reported token usage for one model response. Cached input
// and reasoning are subsets, not additional context tokens.
type Usage struct {
	Limits          *ContextLimits `json:"limits,omitempty"`
	Model           string         `json:"model,omitempty"`
	InputTokens     int64          `json:"input_tokens"`
	OutputTokens    int64          `json:"output_tokens"`
	TotalTokens     int64          `json:"total_tokens"`
	CachedTokens    *int64         `json:"cached_tokens,omitempty"`
	ReasoningTokens *int64         `json:"reasoning_tokens,omitempty"`
}

// Output contains one completed response.
// ModelState replaces the previous adapter state in the same commit as the new history.
type Output struct {
	// ModelDuration is measured once per generation, shared by parallel tool calls.
	ModelDuration time.Duration
	// Silent is an explicit, successfully completed empty assistant response.
	// A missing or malformed provider response must never set this flag.
	Silent     bool
	Messages   []protocol.Message
	ModelState json.RawMessage
	Exchange   Exchange
	Usage      *Usage
}

// EndsTurn is independent of outstanding background jobs. Tool results
// and explicit progress messages require another inference.
func (o Output) EndsTurn() bool {
	if len(o.Messages) == 0 {
		return o.Silent
	}
	for _, m := range o.Messages {
		if m.Kind != protocol.AssistantMessage {
			return false
		}
	}
	return o.Messages[len(o.Messages)-1].Phase != protocol.Commentary
}

// Model generates a complete response without dispatching tools itself.
type Model interface {
	Generate(context.Context, Input) (Output, error)
}
