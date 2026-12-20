// Package modelcontext defines the boundary between the engine and LLM adapters.
package modelcontext

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/akzj/zeroloop/history"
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
}

func Snapshot(reader history.Reader, agent protocol.AgentRef, through history.Seq) History {
	return snapshot{reader: reader, agent: agent, through: through}
}

func (s snapshot) Through() history.Seq { return s.through }
func (s snapshot) ReadAfter(ctx context.Context, after history.Seq) ([]history.Entry, error) {
	if after >= s.through {
		return nil, ctx.Err()
	}
	return s.reader.ReadHistory(ctx, s.agent, after, s.through)
}

type Input struct {
	Agent      protocol.AgentRef
	History    History
	ModelState json.RawMessage
	// ContextSummary, when set, is working memory that replaces history before
	// ContextFrom. Adapters should prepend it and only replay from ContextFrom.
	ContextSummary string
	ContextFrom    history.Seq
}

// ReadActive returns history entries that belong in the model context: those
// with Seq >= from when from > 0, otherwise the full committed prefix.
func ReadActive(ctx context.Context, hist History, from history.Seq) ([]history.Entry, error) {
	if hist == nil {
		return nil, fmt.Errorf("missing model history")
	}
	after := history.Seq(0)
	if from > 0 {
		after = from - 1
	}
	return hist.ReadAfter(ctx, after)
}

// Exchange is the provider request/response pair for debugging. Adapters should
// fill Request before the network call and Response after it, including when
// returning an error after the request was built.
type Exchange struct {
	Request  json.RawMessage
	Response json.RawMessage
}

// Usage is provider-reported token usage for one model response. Cached input
// and reasoning are subsets, not additional context tokens.
type Usage struct {
	Model           string `json:"model,omitempty"`
	InputTokens     int64  `json:"input_tokens"`
	OutputTokens    int64  `json:"output_tokens"`
	TotalTokens     int64  `json:"total_tokens"`
	CachedTokens    *int64 `json:"cached_tokens,omitempty"`
	ReasoningTokens *int64 `json:"reasoning_tokens,omitempty"`
}

// Output contains one completed response. If Wait is present it must be last.
// ModelState replaces the previous adapter state in the same commit as the new history.
type Output struct {
	Messages   []protocol.Message
	ModelState json.RawMessage
	Exchange   Exchange
	Usage      *Usage
}

// Model generates a complete response without dispatching tools itself.
type Model interface {
	Generate(context.Context, Input) (Output, error)
}
