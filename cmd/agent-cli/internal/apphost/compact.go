package apphost

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/compact"
	"github.com/akzj/zeroloop/history"
	"github.com/akzj/zeroloop/modelcontext"
)

// CompactResult is returned to CLI/WebUI after a successful compact.
type CompactResult struct {
	Summary     string          `json:"summary"`
	ContextFrom history.Seq     `json:"context_from"`
	Intent      string          `json:"intent,omitempty"`
	DumpDir     string          `json:"dump_dir,omitempty"`
	Details     compact.Details `json:"details"`
}

// Compact runs the host Compactor (IGC) and applies the result to the engine.
func (a *App) Compact(ctx context.Context, ref zeroloop.AgentRef) (out CompactResult, err error) {
	if !a.beginManualCompact(ref) {
		return CompactResult{}, errCompacting
	}
	defer func() { a.endCompact(ref, false, out, err) }()
	status, err := a.Engine.Status(ctx, ref)
	if err != nil {
		return CompactResult{}, err
	}
	if status.State != zeroloop.Waiting {
		return CompactResult{}, fmt.Errorf("agent must be waiting to compact (state %q)", status.State)
	}
	if status.Pending > 0 {
		return CompactResult{}, fmt.Errorf("agent has %d pending mailbox events", status.Pending)
	}

	record, err := a.Store.Load(ctx, ref)
	if err != nil {
		return CompactResult{}, err
	}
	cp := record.Checkpoint
	if len(cp.Deliveries) != 0 {
		return CompactResult{}, fmt.Errorf("outstanding deliveries")
	}
	if cp.HistoryThrough == 0 {
		return CompactResult{}, fmt.Errorf("no history to compact")
	}

	input := zeroloop.ModelInput{
		Agent: ref, History: modelcontext.Snapshot(a.Store, ref, cp.HistoryThrough),
		ContextFrom: cp.ContextFrom, ContextSummary: cp.ContextSummary,
	}
	return a.compactContext(ctx, input, 0, func(summary string, from history.Seq) error {
		return a.Engine.ApplyActiveContext(ctx, ref, summary, from)
	})
}

func (a *App) compactContext(ctx context.Context, input zeroloop.ModelInput, keepEntries int, apply func(string, history.Seq) error) (CompactResult, error) {
	ref := input.Agent
	entries, err := modelcontext.ReadActive(ctx, input.History, input.ContextFrom)
	if err != nil {
		return CompactResult{}, err
	}
	if len(entries) == 0 {
		return CompactResult{}, fmt.Errorf("active context is empty")
	}

	completer, err := a.newCompleter(a.agentLLMID(ref))
	if err != nil {
		return CompactResult{}, err
	}

	dumpRoot := filepath.Join(filepath.Dir(a.MetaPath), "compacts", string(ref.WorkspaceID))
	dumpDir, err := compact.NewRunDir(dumpRoot, string(ref.AgentID))
	if err != nil {
		fmt.Fprintf(a.Log, "compact: dump dir: %v\n", err)
		dumpDir = ""
	}

	positioned := compact.BuildMessageBlocks(entries)
	before := compact.Snapshot{
		At: time.Now().UTC(), PreviousSummary: input.ContextSummary,
		ContextFrom: input.ContextFrom, Entries: entries, Blocks: positioned,
	}

	result, err := compact.NewIGC().Compact(ctx, compact.Input{
		PreviousSummary:   input.ContextSummary,
		Entries:           entries,
		Completer:         completer,
		KeepRecentTurns:   2,
		KeepRecentEntries: keepEntries,
	})
	if err == nil {
		err = apply(result.Summary, result.ContextFrom)
	}
	if err != nil {
		if dumpDir != "" {
			afterFail := compact.Snapshot{At: time.Now().UTC(), Intent: result.Intent}
			if dumpErr := compact.DumpRun(dumpDir, before, afterFail, result.Intent); dumpErr != nil {
				fmt.Fprintf(a.Log, "compact: dump: %v\n", dumpErr)
			}
		}
		if errors.Is(err, compact.ErrNothingToCompact) {
			return CompactResult{}, fmt.Errorf("%w (active context already short; keep-recent leaves nothing to drop)", err)
		}
		return CompactResult{}, err
	}

	afterEntries := filterFrom(entries, result.ContextFrom)
	after := compact.Snapshot{
		At: time.Now().UTC(), PreviousSummary: input.ContextSummary,
		Summary: result.Summary, ContextFrom: result.ContextFrom,
		Entries: afterEntries, Blocks: compact.BuildMessageBlocks(afterEntries),
		Intent: result.Intent, Details: &result.Details,
	}
	if dumpDir != "" {
		if err := compact.DumpRun(dumpDir, before, after, result.Intent); err != nil {
			fmt.Fprintf(a.Log, "compact: dump: %v\n", err)
		}
	}

	return CompactResult{
		Summary: result.Summary, ContextFrom: result.ContextFrom,
		Intent: result.Intent, DumpDir: dumpDir, Details: result.Details,
	}, nil
}

func filterFrom(entries []history.Entry, from history.Seq) []history.Entry {
	out := make([]history.Entry, 0, len(entries))
	for _, e := range entries {
		if e.Seq >= from {
			out = append(out, e)
		}
	}
	return out
}
