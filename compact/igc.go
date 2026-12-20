package compact

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

const (
	defaultIntentMaxTokens  = 2048
	defaultCompactMaxTokens = 12000
)

// IGC is the two-phase (intent → compact) scheme.
type IGC struct {
	intentPrompt  string
	compactPrompt string
}

// NewIGC returns the default two-phase Compactor.
func NewIGC() *IGC {
	return &IGC{
		intentPrompt:  strings.TrimSpace(intentPrompt),
		compactPrompt: strings.TrimSpace(compactPrompt),
	}
}

// Compact runs intent then compact. Phase-1 failure leaves nothing applied
// (the host must not call ApplyActiveContext on error).
func (c *IGC) Compact(ctx context.Context, in Input) (Result, error) {
	if in.Completer == nil {
		return Result{}, ErrMissingCompleter
	}
	if len(in.Entries) == 0 {
		return Result{}, ErrMissingEntries
	}
	intentLimit := in.IntentMaxTokens
	if intentLimit <= 0 {
		intentLimit = defaultIntentMaxTokens
	}
	compactLimit := in.CompactMaxTokens
	if compactLimit <= 0 {
		compactLimit = defaultCompactMaxTokens
	}

	positioned := BuildMessageBlocks(in.Entries)
	var boundary int
	if in.KeepRecentEntries > 0 {
		boundary = len(in.Entries) - min(in.KeepRecentEntries, (len(in.Entries)+1)/2)
		boundary = safeBoundary(boundary, positioned, func(i int) int { return i })
	} else {
		var err error
		boundary, err = ChooseBoundary(in.Entries, positioned, in.KeepRecentTurns)
		if err != nil {
			return Result{}, err
		}
	}
	dropped := make([]MessageBlock, 0)
	droppedIDs := make([]string, 0)
	for _, p := range positioned {
		if p.End < boundary {
			dropped = append(dropped, p.Block)
			droppedIDs = append(droppedIDs, p.Block.ID)
		}
	}
	if len(dropped) == 0 {
		return Result{}, ErrNothingToCompact
	}
	fromSeq := in.Entries[boundary].Seq

	intent, err := in.Completer.Complete(ctx, c.intentPrompt, serializeActiveForIntent(in.PreviousSummary, positioned), intentLimit)
	if err != nil {
		return Result{}, fmt.Errorf("intent phase: %w", err)
	}
	intent = strings.TrimSpace(intent)
	if intent == "" {
		return Result{}, fmt.Errorf("intent phase: %w", ErrIncomplete)
	}

	payload, err := json.Marshal(map[string]any{
		"maxOutputTokens": compactLimit,
		"intent":          intent,
		"previousMemory":  nullIfEmpty(in.PreviousSummary),
		"blocks":          dropped,
	})
	if err != nil {
		return Result{}, err
	}
	summary, err := in.Completer.Complete(ctx, c.compactPrompt, string(payload), compactLimit)
	if err != nil {
		return Result{}, fmt.Errorf("compact phase: %w", err)
	}
	summary = strings.TrimSpace(summary)
	if summary == "" {
		return Result{}, fmt.Errorf("compact phase: %w", ErrIncomplete)
	}

	return Result{
		Summary:     summary,
		ContextFrom: fromSeq,
		Intent:      intent,
		Details: Details{
			Mode:         "igc",
			Boundary:     boundary,
			DroppedIDs:   droppedIDs,
			KeptFromSeq:  uint64(fromSeq),
			BlockCount:   len(positioned),
			DroppedCount: len(dropped),
		},
	}, nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func serializeActiveForIntent(previous string, positioned []PositionedBlock) string {
	var b strings.Builder
	if previous != "" {
		b.WriteString("## Previous working memory\n")
		b.WriteString(previous)
		b.WriteString("\n\n")
	}
	b.WriteString("## Active context (to be partially compacted)\n")
	for _, p := range positioned {
		fmt.Fprintf(&b, "### history://%s (%s)\n", p.Block.ID, p.Block.Role)
		b.WriteString(p.Block.Content)
		b.WriteByte('\n')
		for _, tr := range p.Block.ToolResults {
			fmt.Fprintf(&b, "#### toolResult history://%s\n%s\n", tr.ID, tr.Content)
		}
		b.WriteByte('\n')
	}
	return b.String()
}
