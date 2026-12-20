package compact

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/akzj/zeroloop/history"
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
	if len(positioned) == 0 {
		return Result{}, ErrNothingToCompact
	}
	rawPlan, err := in.Completer.Complete(ctx, c.intentPrompt, serializeActiveForIntent(in.PreviousSummary, positioned), intentLimit)
	if err != nil {
		return Result{}, fmt.Errorf("intent phase: %w", err)
	}
	plan, err := parseIntentPlan(rawPlan)
	if err != nil {
		return Result{}, fmt.Errorf("intent phase: %w", err)
	}
	boundary, err := resolveKeepFrom(plan.KeepFrom, positioned, len(in.Entries))
	if err != nil {
		return Result{}, fmt.Errorf("intent phase: %w", err)
	}
	// Honor explicit constraints from older package callers. The app does not set them.
	if in.KeepRecentEntries > 0 {
		boundary = min(boundary, len(in.Entries)-min(in.KeepRecentEntries, (len(in.Entries)+1)/2))
	} else if in.KeepRecentTurns > 0 {
		limit, err := ChooseBoundary(in.Entries, positioned, in.KeepRecentTurns)
		if err != nil {
			return Result{}, err
		}
		boundary = min(boundary, limit)
	}
	boundary = safeBoundary(boundary, positioned, func(i int) int { return i })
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
	var fromSeq history.Seq
	if boundary == len(in.Entries) {
		fromSeq = in.Entries[boundary-1].Seq + 1
		if fromSeq == 0 {
			return Result{}, fmt.Errorf("compact: history cursor overflow")
		}
	} else {
		fromSeq = in.Entries[boundary].Seq
	}

	payload, err := json.Marshal(map[string]any{
		"maxOutputTokens": compactLimit,
		"intent":          plan.Intent,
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
		Intent:      plan.Intent,
		Details: Details{
			Mode:              "igc",
			Boundary:          boundary,
			RequestedKeepFrom: plan.KeepFrom,
			DroppedIDs:        droppedIDs,
			KeptFromSeq:       uint64(fromSeq),
			BlockCount:        len(positioned),
			DroppedCount:      len(dropped),
		},
	}, nil
}

type intentPlan struct {
	KeepFrom string `json:"keep_from"`
	Intent   string `json:"intent"`
}

func parseIntentPlan(raw string) (intentPlan, error) {
	raw = strings.TrimSpace(raw)
	if first, rest, ok := strings.Cut(raw, "\n"); ok &&
		(strings.TrimSpace(first) == "```json" || strings.TrimSpace(first) == "```") && strings.HasSuffix(rest, "\n```") {
		raw = strings.TrimSuffix(rest, "\n```")
	}
	var plan intentPlan
	if err := json.Unmarshal([]byte(raw), &plan); err != nil {
		return intentPlan{}, fmt.Errorf("%w: expected a JSON plan: %v", ErrIncomplete, err)
	}
	plan.KeepFrom = strings.TrimSpace(plan.KeepFrom)
	plan.Intent = strings.TrimSpace(plan.Intent)
	if plan.KeepFrom == "" || plan.Intent == "" {
		return intentPlan{}, fmt.Errorf("%w: keep_from and intent are required", ErrIncomplete)
	}
	return plan, nil
}

func resolveKeepFrom(keep string, positioned []PositionedBlock, entryCount int) (int, error) {
	switch keep {
	case "all":
		return 0, nil
	case "none":
		return entryCount, nil
	}
	for _, p := range positioned {
		if p.Block.ID == keep {
			return p.Start, nil
		}
	}
	return 0, fmt.Errorf("%w: keep_from must be a supplied block ID, all, or none", ErrIncomplete)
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
	b.WriteString("## Active context (oldest block first)\n")
	for _, p := range positioned {
		fmt.Fprintf(&b, "### history://%s (%s, %s)\n", p.Block.ID, p.Block.Role, p.Block.Kind)
		b.WriteString(p.Block.Content)
		b.WriteByte('\n')
		for _, tr := range p.Block.ToolResults {
			fmt.Fprintf(&b, "#### toolResult history://%s\n%s\n", tr.ID, tr.Content)
		}
		b.WriteByte('\n')
	}
	return b.String()
}
