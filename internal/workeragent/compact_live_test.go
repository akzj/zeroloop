package workeragent

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/workeragent/compact"
	"github.com/akzj/zeroloop/pkg/engine"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
)

// Explicit opt-in: sends a local development snapshot to the configured model.
// No tool handler, mailbox writes or access to a running session.
func TestDeepSeekLiveCompactSnapshot(t *testing.T) {
	if os.Getenv("ZEROLOOP_COMPACT_LIVE") != "1" {
		t.Skip("requires explicit live model opt-in")
	}
	var a struct {
		Ref        engine.AgentRef
		Checkpoint engine.Checkpoint
		History    imageTestHistory
	}
	raw, err := os.ReadFile(os.Getenv("ZEROLOOP_AGENT_SNAPSHOT"))
	if err != nil || json.Unmarshal(raw, &a) != nil || len(a.History) == 0 {
		t.Fatal("invalid agent snapshot")
	}
	cp := a.Checkpoint
	in := engine.ModelInput{Agent: a.Ref, History: a.History, ModelState: cp.ModelState, LastModelInputThrough: cp.LastModelInputThrough, ContextSummary: cp.ContextSummary, ManualCompact: true}
	usage := cp.ContextUsage
	if cp.SnapshotRef != nil || usage == nil {
		t.Fatal("requires an uncompressed snapshot with a usage sample")
	}
	if os.Getenv("ZEROLOOP_COMPACT_CASE") != "" {
		var b compact.Snapshot
		raw, err = os.ReadFile(os.Getenv("ZEROLOOP_COMPACT_CASE"))
		if err != nil || json.Unmarshal(raw, &b) != nil || b.Agent != a.Ref {
			t.Fatal("invalid before snapshot")
		}
		a.History = b.Entries
		in.History = a.History
		in.LastModelInputThrough = b.LastModelInputThrough
		in.ContextSummary = b.PreviousSummary
		usage = &modelcontext.Usage{TotalTokens: b.LastUsageTokens}
	}
	cfg := Config{Profile: DeepSeekProfile, Provider: "messages", Model: os.Getenv("ZEROLOOP_LIVE_MODEL"), BaseURL: os.Getenv("ZEROLOOP_LIVE_BASE"), APIKeyEnv: os.Getenv("ZEROLOOP_LIVE_KEY_ENV"), IdleTimeout: 5 * time.Minute, IntentEnabled: true, Jobs: &JobClient{}, ToolHTTP: &http.Client{}}
	model, update, closeModel, err := directModel(cfg)
	if err != nil {
		t.Fatal("model configuration invalid")
	}
	defer closeModel()
	ds := model.(conversationModel).Model.(*dsModel)
	measure := func(input engine.ModelInput) int {
		messages, _, err := ds.replay(context.Background(), input, true)
		if err != nil {
			t.Fatal("replay failed")
		}
		data, _ := json.Marshal(messages)
		return len(data)
	}
	// Probe the same Messages request shape before and after. No generated action
	// is consumed. max_tokens bounds the output even when the model wants tools.
	tokens := func(input engine.ModelInput) int64 {
		msgs, _, err := ds.replay(t.Context(), input, true)
		if err != nil {
			t.Fatal("cannot replay")
		}
		req := ds.request
		req.Stream = false
		req.Messages = msgs
		req.MaxTokens = 16
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		r, err := ds.call(ctx, input.Agent, req)
		if err != nil && r.Stop != "max_tokens" {
			t.Errorf("probe failed: %s", classifyModelError(err).code)
		}
		return r.Usage.Input + r.Usage.Cached + r.Usage.Created
	}
	before := measure(in)
	t.Logf("entries=%d usage=%d replay_bytes=%d", len(a.History), usage.TotalTokens, before)
	applied := false
	update(t.Context(), in, usage, func(summary string, removed []history.Seq) error {
		kept := imageTestHistory{}
		protected := modelcontext.ProtectedEntries(a.History, in.LastModelInputThrough)
		var latest history.Seq
		pairs := map[string]bool{}
		for _, e := range a.History {
			if e.Kind == engine.UserMessage {
				latest = e.Seq
			}
			drop := slices.Contains(removed, e.Seq)
			if _, ok := protected[e.Seq]; ok && drop {
				t.Fatal("removed protected entry")
			}
			if e.Kind == engine.ToolCall {
				pairs[e.CallID] = drop
			}
			if e.Kind == engine.ToolResult && pairs[e.CallID] != drop {
				t.Fatal("split tool pair")
			}
			if !drop {
				kept = append(kept, e)
			}
		}
		if len(summary) == 0 || slices.Contains(removed, latest) {
			t.Fatal("missing summary or latest request")
		}
		prior := in
		in.History = kept
		in.ContextSummary = summary
		in.ModelState = projectDeepSeekState(in.ModelState, cp.SnapshotRef.Active(cp.HistoryThrough).Without(removed))
		after := measure(in)
		t.Logf("removed=%d kept=%d protected=%d pairs=%d summary_bytes=%d replay_bytes=%d", len(removed), len(kept), len(protected), len(pairs), len(summary), after)
		if os.Getenv("ZEROLOOP_COMPACT_MEASURE") == "1" {
			a, b := tokens(prior), tokens(in)
			t.Logf("input_tokens_before=%d input_tokens_after=%d", a, b)
			if a <= b || b <= 0 || b >= 200000 {
				t.Error("missing token reduction")
			}
		}
		if len(removed) == 0 || after >= before {
			t.Error("no reduction")
		}
		applied = true
		return nil
	})
	if !applied {
		t.Fatal("not applied")
	}
}
