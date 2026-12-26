package compact

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
)

const maxOutputTokens = 12000
const maxIntentTokens = 2048

func Compact(ctx context.Context, in Input) (Result, error) {
	if in.Completer == nil {
		return Result{}, ErrMissingCompleter
	}
	blocks := BuildMessageBlocks(in.Entries)
	type candidate struct {
		MessageBlock
		Protected        bool                          `json:"protected"`
		ProtectionReason modelcontext.ProtectionReason `json:"protection_reason,omitempty"`
	}
	protection := modelcontext.ProtectedEntries(in.Entries, in.LastModelInputThrough)
	promptBlocks := make([]candidate, 0, len(blocks))
	removable := make(map[string][]history.Seq)
	for _, block := range blocks {
		var reason modelcontext.ProtectionReason
		for _, seq := range block.Entries {
			if reason = protection[seq]; reason != "" {
				break
			}
		}
		promptBlocks = append(promptBlocks, candidate{block.Block, reason != "", reason})
		if reason == "" {
			removable[block.Block.ID] = block.Entries
		}
	}
	if len(removable) == 0 {
		return Result{}, ErrNothingToCompact
	}

	if in.RequestIntent == nil {
		return Result{}, fmt.Errorf("intent phase: %w", ErrMissingCompleter)
	}
	rawIntent, err := in.RequestIntent(ctx, strings.TrimSpace(intentPrompt), maxIntentTokens)
	if err != nil {
		return Result{}, fmt.Errorf("intent phase: %w", err)
	}
	var handoff struct {
		Intent string `json:"intent"`
	}
	if !decodeObject(rawIntent, &handoff) || strings.TrimSpace(handoff.Intent) == "" {
		return Result{}, fmt.Errorf("intent phase: %w", ErrIncomplete)
	}
	payload, err := json.Marshal(struct {
		Intent          string      `json:"intent"`
		PreviousSummary string      `json:"previous_summary"`
		TotalTokens     int64       `json:"total_tokens"`
		Blocks          []candidate `json:"blocks"`
	}{strings.TrimSpace(handoff.Intent), in.PreviousSummary, in.TotalTokens, promptBlocks})
	if err != nil {
		return Result{}, err
	}
	raw, err := in.Completer.Complete(ctx, strings.TrimSpace(compactPrompt), string(payload), maxOutputTokens)
	if err != nil {
		return Result{}, err
	}
	plan, err := parsePlan(raw)
	if err != nil {
		return Result{}, err
	}
	if len(plan.BlocksToRemove) == 0 {
		return Result{}, ErrNothingToCompact
	}

	result := Result{Intent: strings.TrimSpace(handoff.Intent), Summary: strings.TrimSpace(plan.Summary), BlocksToRemove: plan.BlocksToRemove}
	if result.Summary == "" {
		result.Summary = in.PreviousSummary
	}
	for _, id := range plan.BlocksToRemove {
		members, ok := removable[id]
		if !ok {
			return Result{}, fmt.Errorf("%w: block %q is unknown, protected or duplicated", ErrIncomplete, id)
		}
		delete(removable, id)
		result.Remove = append(result.Remove, members...)
	}
	slices.Sort(result.Remove)
	return result, nil
}

type plan struct {
	BlocksToRemove []string `json:"blocks_to_remove"`
	Summary        string   `json:"summary"`
}

func decodeObject(raw string, dst any) bool {
	raw = strings.TrimSpace(raw)
	if first, rest, ok := strings.Cut(raw, "\n"); ok &&
		(strings.TrimSpace(first) == "```json" || strings.TrimSpace(first) == "```") && strings.HasSuffix(rest, "\n```") {
		raw = strings.TrimSuffix(rest, "\n```")
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(dst) == nil && decoder.Decode(new(any)) == io.EOF
}

func parsePlan(raw string) (plan, error) {
	var result plan
	if !decodeObject(raw, &result) || result.BlocksToRemove == nil {
		return plan{}, fmt.Errorf("%w: expected a JSON object with a blocks_to_remove array", ErrIncomplete)
	}
	return result, nil
}
