// Package compact provides reusable context-compaction schemes for zeroloop hosts.
// The engine only stores ContextSummary/ContextFrom; hosts call a Compactor then
// ApplyActiveContext. This package is optional and is never imported by the engine.
package compact

import (
	"context"

	"github.com/akzj/zeroloop/history"
)

// Completer is a no-tools text completion used by compaction schemes.
type Completer interface {
	Complete(ctx context.Context, system, user string, maxTokens int) (string, error)
}

// Compactor turns an active-context entry slice into working memory + keep-from.
type Compactor interface {
	Compact(ctx context.Context, in Input) (Result, error)
}

// Input is the active context visible to the model before compaction.
type Input struct {
	PreviousSummary string
	Entries         []history.Entry
	Completer       Completer
	// KeepRecentTurns keeps at least this many user/recv_from turns verbatim.
	// Zero defaults to 2.
	KeepRecentTurns int
	// KeepRecentEntries opts into a bounded suffix instead of whole turns.
	// A long tool-driven turn can then be compacted without waiting for user input.
	KeepRecentEntries int
	// IntentMaxTokens / CompactMaxTokens bound phase outputs. Zero uses defaults.
	IntentMaxTokens  int
	CompactMaxTokens int
}

// Result is applied by the host via Engine.ApplyActiveContext.
type Result struct {
	Summary     string
	ContextFrom history.Seq
	Intent      string
	Details     Details
}

// Details carries scheme-specific debug metadata.
type Details struct {
	Mode         string   `json:"mode"`
	Boundary     int      `json:"boundary"`
	DroppedIDs   []string `json:"dropped_ids,omitempty"`
	KeptFromSeq  uint64   `json:"kept_from_seq"`
	BlockCount   int      `json:"block_count"`
	DroppedCount int      `json:"dropped_count"`
}
