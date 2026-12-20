package apphost

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/akzj/zeroloop"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/cliconfig"
	"github.com/akzj/zeroloop/compact"
	"github.com/akzj/zeroloop/history"
	"github.com/akzj/zeroloop/modelcontext"
)

var errCompacting = errors.New("agent is compacting context")

type compactAttempt struct {
	through, from history.Seq
	window        int64
}

func (a *App) autoCompact(ctx context.Context, input zeroloop.ModelInput, usage *modelcontext.Usage, apply func(string, history.Seq) error) {
	window, _ := a.compactWindow(input.Agent)
	if !shouldAutoCompact(window, usage) {
		return
	}

	// No retry on the same measurement when a new message wakes an idle
	// agent. A new model response or a different tier can trigger again.
	attempt := compactAttempt{input.History.Through(), input.ContextFrom, window}
	a.mu.Lock()
	if a.compactAttempt[input.Agent] == attempt || a.compacting[input.Agent] {
		a.mu.Unlock()
		return
	}
	if a.compactAttempt == nil {
		a.compactAttempt = make(map[zeroloop.AgentRef]compactAttempt)
	}
	a.compactAttempt[input.Agent] = attempt
	a.markCompacting(input.Agent, true)
	a.mu.Unlock()

	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	out, err := a.compactContext(ctx, input, 16, apply)
	a.endCompact(input.Agent, true, out, err)
	if err != nil && !errors.Is(err, compact.ErrNothingToCompact) && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(a.Log, "auto compact %s: %v\n", input.Agent.AgentID, err)
	}
}

func shouldAutoCompact(window int64, usage *modelcontext.Usage) bool {
	if window <= 0 || usage == nil {
		return false
	}
	if usage.TotalTokens > 0 {
		return usage.TotalTokens >= window
	}
	input, output := max(int64(0), usage.InputTokens), max(int64(0), usage.OutputTokens)
	return input >= window || output >= window-input
}

func (a *App) compactPolicy(llmID string) cliconfig.CompactPolicy {
	llm, err := a.Settings.LLM(llmID)
	if err != nil || (llmID == a.DefaultLLMID && a.ModelOverride != "" && a.ModelOverride != llm.Model) {
		return cliconfig.CompactPolicy{}
	}
	return llm.CompactPolicy
}

func (a *App) compactWindow(ref zeroloop.AgentRef) (int64, []int64) {
	a.mu.Lock()
	meta := a.workspaceMetaLocked(ref.WorkspaceID).Agents[string(ref.AgentID)]
	a.mu.Unlock()
	policy := a.compactPolicy(meta.LLMID)
	window := policy.CompactWindowTokens
	if meta.CompactWindow != nil && policy.Allows(*meta.CompactWindow) {
		window = *meta.CompactWindow
	}
	tiers := slices.Clone(policy.CompactWindows)
	if policy.CompactWindowTokens > 0 && !slices.Contains(tiers, policy.CompactWindowTokens) {
		tiers = append(tiers, policy.CompactWindowTokens)
	}
	slices.Sort(tiers)
	return window, tiers
}

func (a *App) SetCompactWindow(ref zeroloop.AgentRef, window int64) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	id := string(ref.AgentID)
	group := a.workspaceMetaLocked(ref.WorkspaceID)
	prev, ok := group.Agents[id]
	if !ok {
		return zeroloop.ErrNotFound
	}
	if !a.compactPolicy(prev.LLMID).Allows(window) {
		return fmt.Errorf("unsupported compaction window: %d", window)
	}
	next := prev
	next.CompactWindow = &window
	group.Agents[id] = next
	if err := SaveSessionMeta(a.MetaPath, a.Meta); err != nil {
		group.Agents[id] = prev
		return err
	}
	return nil
}

// markCompacting is called with mu held so starts and finishes publish in order.
func (a *App) markCompacting(ref zeroloop.AgentRef, auto bool) {
	if a.compacting == nil {
		a.compacting = make(map[zeroloop.AgentRef]bool)
	}
	a.compacting[ref] = true
	a.Bus.Publish("compact.start", map[string]any{"workspace_id": ref.WorkspaceID, "agent": ref.AgentID, "automatic": auto})
}

func (a *App) isCompacting(ref zeroloop.AgentRef) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.compacting[ref]
}

func (a *App) beginManualCompact(ref zeroloop.AgentRef) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.compacting[ref] {
		return false
	}
	a.markCompacting(ref, false)
	return true
}

func (a *App) endCompact(ref zeroloop.AgentRef, auto bool, out CompactResult, err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.compacting, ref)
	if err != nil {
		payload := map[string]any{"workspace_id": ref.WorkspaceID, "agent": ref.AgentID, "automatic": auto}
		if !errors.Is(err, compact.ErrNothingToCompact) && !errors.Is(err, context.Canceled) {
			payload["error"] = err.Error()
		}
		a.Bus.Publish("compact.failed", payload)
		return
	}
	a.Bus.Publish("compact.done", map[string]any{
		"workspace_id": ref.WorkspaceID, "agent": ref.AgentID, "automatic": auto, "context_from": out.ContextFrom,
		"dump_dir": out.DumpDir, "dropped": out.Details.DroppedCount,
	})
}
