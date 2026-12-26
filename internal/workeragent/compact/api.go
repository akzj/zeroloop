// Package compact selects history blocks to remove from the model's context.
package compact

import (
	"context"

	"github.com/akzj/zeroloop/pkg/engine/history"
)

// Completer is a no-tools text completion used for compaction.
type Completer interface {
	Complete(ctx context.Context, system, user string, maxTokens int) (string, error)
}

type Input struct {
	// RequestIntent replays the working agent without committing a model turn.
	RequestIntent         func(ctx context.Context, instruction string, maxTokens int) (string, error)
	PreviousSummary       string
	LastModelInputThrough history.Seq
	Entries               []history.Entry
	Completer             Completer
	TotalTokens           int64
}

type Result struct {
	Intent         string
	Summary        string
	BlocksToRemove []string
	Remove         []history.Seq
}
