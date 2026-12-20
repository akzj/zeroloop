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
	// KeepRecentTurns optionally protects this many recent user/recv_from turns.
	// Zero leaves the choice to the model.
	KeepRecentTurns int
	// KeepRecentEntries optionally protects a recent suffix, taking precedence
	// over KeepRecentTurns. Zero leaves the choice to the model.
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
	Mode              string   `json:"mode"`
	Boundary          int      `json:"boundary"`
	RequestedKeepFrom string   `json:"requested_keep_from,omitempty"`
	DroppedIDs        []string `json:"dropped_ids,omitempty"`
	KeptFromSeq       uint64   `json:"kept_from_seq"`
	BlockCount        int      `json:"block_count"`
	DroppedCount      int      `json:"dropped_count"`
}
