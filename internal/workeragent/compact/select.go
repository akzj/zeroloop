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
	blocks := selectionBlocks(in.Entries, modelcontext.ProtectedEntries(in.Entries, in.LastModelInputThrough))
	promptBlocks := make([]MessageBlock, 0, len(blocks))
	var allowed []string
	removable := make(map[string][]history.Seq)
	for _, block := range blocks {
		promptBlocks = append(promptBlocks, block.Block)
		if !block.Block.Protected {
			removable[block.Block.ID] = block.Entries
			allowed = append(allowed, block.Block.ID)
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
	intent, err := ParseIntent(rawIntent)
	if err != nil {
		return Result{}, fmt.Errorf("intent phase: %w", err)
	}
	payload, err := json.Marshal(struct {
		Intent          string         `json:"intent"`
		PreviousSummary string         `json:"previous_summary"`
		TotalTokens     int64          `json:"total_tokens"`
		Blocks          []MessageBlock `json:"blocks"`
		AllowedIDs      []string       `json:"allowed_ids"`
	}{intent, in.PreviousSummary, in.TotalTokens, promptBlocks, allowed})
	if err != nil {
		return Result{}, err
	}
	var plan plan
	err = in.Completer.Complete(ctx, strings.TrimSpace(compactPrompt), string(payload), maxOutputTokens, func(raw string) error {
		failure := &SelectionError{Allowed: len(allowed)}
		candidate, err := parsePlan(raw)
		if err != nil {
			failure.cause = err
			return failure
		}
		seen := make(map[string]bool, len(candidate.BlocksToRemove))
		for _, id := range candidate.BlocksToRemove {
			if _, ok := removable[id]; !ok {
				failure.reject(ErrDisallowedID, id)
				continue
			}
			if seen[id] {
				failure.reject(ErrDuplicateID, id)
			}
			seen[id] = true
		}
		if failure.cause != nil {
			return failure
		}
		plan = candidate
		return nil
	})
	if err != nil {
		return Result{}, err
	}
	if plan.BlocksToRemove == nil {
		return Result{}, ErrIncomplete
	}
	if len(plan.BlocksToRemove) == 0 {
		return Result{}, ErrNothingToCompact
	}

	result := Result{Intent: intent, Summary: strings.TrimSpace(plan.Summary), BlocksToRemove: plan.BlocksToRemove}
	if result.Summary == "" {
		result.Summary = in.PreviousSummary
	}
	for _, id := range plan.BlocksToRemove {
		result.Remove = append(result.Remove, removable[id]...)
	}
	slices.Sort(result.Remove)
	return result, nil
}

// ParseIntent is shared by phase-local retries and the final handoff.
func ParseIntent(raw string) (string, error) {
	var v struct {
		Intent string `json:"intent"`
	}
	if !decodeObject(raw, &v) || strings.TrimSpace(v.Intent) == "" {
		return "", ErrIntentFormat
	}
	return strings.TrimSpace(v.Intent), nil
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

// ValidateHandoff adds optional provider checks without changing block selection.
func ValidateHandoff(raw, latestUserID string) error {
	p, err := parsePlan(raw)
	if err != nil {
		return err
	}
	if len(p.BlocksToRemove) == 0 {
		return nil
	}
	if latestUserID != "" && slices.Contains(p.BlocksToRemove, latestUserID) {
		return ErrLatestUser
	}
	if strings.TrimSpace(p.Summary) == "" {
		return ErrEmptySummary
	}
	return nil
}

func parsePlan(raw string) (plan, error) {
	var result plan
	if !decodeObject(raw, &result) || result.BlocksToRemove == nil {
		return plan{}, ErrPlanFormat
	}
	return result, nil
}
