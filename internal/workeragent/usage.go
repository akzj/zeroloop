package workeragent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	sp "github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/internal/workeragent/jsonstore"
	"github.com/akzj/zeroloop/pkg/engine"
	"github.com/akzj/zeroloop/protocol"
)

type usageMeter struct {
	store         *jsonstore.Store
	client        *http.Client
	origin, model string
	wake          chan struct{}
	done          chan struct{}
	stop          context.CancelFunc
	flushMu       sync.Mutex
	mu            sync.Mutex
	inflight      map[string]bool
}
type attemptKey struct{}
type attemptInfo struct {
	ref     protocol.AgentRef
	purpose string
	attempt int
}

func withAttempt(ctx context.Context, ref protocol.AgentRef, purpose string, n int) context.Context {
	return context.WithValue(ctx, attemptKey{}, attemptInfo{ref, purpose, n})
}
func (m *usageMeter) start(ctx context.Context) {
	ctx, m.stop = context.WithCancel(ctx)
	m.done = make(chan struct{})
	m.wake = make(chan struct{}, 1)
	m.inflight = map[string]bool{}
	go func() {
		defer close(m.done)
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for {
			m.flush(ctx, "")
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			case <-m.wake:
			}
		}
	}()
}
func (m *usageMeter) flush(ctx context.Context, ws string) bool {
	ok := true
	files, err := m.store.UsageFiles()
	if err != nil {
		slog.Warn("usage.list_failed")
		return false
	}
	for _, path := range files {
		if ws != "" && !jsonstore.UsageInWorkspace(path, ws) {
			continue
		}
		if ctx.Err() != nil {
			return false
		}
		m.flushMu.Lock()
		ok = m.report(ctx, path) && ok
		m.flushMu.Unlock()
	}
	return ok
}
func (m *usageMeter) report(ctx context.Context, path string) bool {
	var r sp.UsageRecord
	m.mu.Lock()
	err := m.store.PendingUsage(ctx, path, &r)
	busy := m.inflight[r.ID]
	m.mu.Unlock()
	if err != nil {
		return os.IsNotExist(err)
	}
	if busy {
		return true
	}
	if err = m.post(ctx, "/v1/usage", r, nil); err != nil {
		slog.Warn("usage.report_pending", "request_id", r.ID)
		return false
	}
	if err = m.store.AckUsage(path); err != nil {
		slog.Warn("usage.ack_failed", "request_id", r.ID)
	}
	return true
}
func (m *usageMeter) post(ctx context.Context, path string, in, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	data, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(m.origin, "/")+path, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := m.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return errors.New("accounting service unavailable")
	}
	if out != nil {
		return json.NewDecoder(res.Body).Decode(out)
	}
	return nil
}

// Write an unknown receipt before sending. A crash between the provider call
// and the final atomic write can never turn an unobserved charge into a zero.
func (m *usageMeter) begin(ctx context.Context, a attemptInfo) (func(int, []byte), error) {
	if err := m.checkBudget(ctx, a.ref); err != nil {
		return nil, err
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	start := time.Now()
	model := m.model
	if b, ok := ctx.Value(tenantKey{}).(sp.ModelBinding); ok {
		model = b.Model
	}
	r := sp.UsageRecord{RunStarted: engine.RunStarted(ctx), ID: hex.EncodeToString(id[:]), ChatRef: sp.ChatRef{WorkspaceID: string(a.ref.WorkspaceID), AgentID: string(a.ref.AgentID)}, Model: model, Created: start.UTC(), Attempt: a.attempt, Purpose: a.purpose, Missing: true, Status: "unknown"}
	m.mu.Lock()
	err := m.store.SaveUsage(ctx, r.WorkspaceID, r.ID, r)
	if err == nil {
		m.inflight[r.ID] = true
	}
	m.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return func(code int, body []byte) {
		r.Duration = time.Since(start).Milliseconds()
		parseUsage(&r, code, body)
		if binding, ok := ctx.Value(tenantKey{}).(sp.ModelBinding); ok {
			r.Model = binding.Model
		}
		m.mu.Lock()
		if err := m.store.SaveUsage(context.WithoutCancel(ctx), r.WorkspaceID, r.ID, r); err != nil {
			slog.Error("usage.write_failed", "request_id", r.ID)
		}
		delete(m.inflight, r.ID)
		m.mu.Unlock()
		select {
		case m.wake <- struct{}{}:
		default:
		}
	}, nil
}
func parseUsage(r *sp.UsageRecord, code int, body []byte) {
	if code == 0 {
		return
	}
	r.Status = "failed"
	var v struct {
		Model, Status string
		Usage         map[string]json.RawMessage
	}
	if json.Unmarshal(body, &v) != nil {
		return
	}
	if code/100 == 2 && (v.Status == "" || v.Status == "completed") {
		r.Status = "completed"
	}
	if v.Model != "" && len(v.Model) <= 256 {
		r.Model = v.Model
	}
	read := func(names ...string) *int64 {
		for _, name := range names {
			items := v.Usage
			parts := strings.Split(name, ".")
			if len(parts) == 2 {
				items = nil
				_ = json.Unmarshal(v.Usage[parts[0]], &items)
			}
			var n *int64
			if json.Unmarshal(items[parts[len(parts)-1]], &n) == nil && n != nil && *n >= 0 && *n <= 1<<39 {
				return n
			}
		}
		return nil
	}
	input, output, total := read("input_tokens", "prompt_tokens"), read("output_tokens", "completion_tokens"), read("total_tokens")
	if input != nil {
		r.Input = *input
	}
	if output != nil {
		r.Output = *output
	}
	for _, field := range []string{"cache_read_input_tokens", "cache_creation_input_tokens"} {
		if v := read(field); v != nil {
			r.Input += *v
		}
	}
	r.Total = r.Input + r.Output
	if total != nil && *total >= r.Total {
		r.Total = *total
	}
	r.Missing = total == nil && (input == nil || output == nil)
	if v := read("input_tokens_details.cached_tokens", "prompt_tokens_details.cached_tokens", "prompt_cache_hit_tokens", "cache_read_input_tokens"); v != nil && *v <= r.Input {
		r.Cached = v
	}
	if v := read("output_tokens_details.reasoning_tokens", "completion_tokens_details.reasoning_tokens"); v != nil && *v <= r.Output {
		r.Reasoning = v
	}
}

func (m *usageMeter) budget(ctx context.Context, ref protocol.AgentRef) (v sp.BudgetView, err error) {
	req := sp.BudgetRequest{ChatRef: sp.ChatRef{WorkspaceID: string(ref.WorkspaceID), AgentID: string(ref.AgentID)}, RunStarted: engine.RunStarted(ctx)}
	err = m.post(ctx, "/v1/budget", req, &v)
	return
}
func (m *usageMeter) limit(ctx context.Context, ref protocol.AgentRef) (int, error) {
	v, err := m.budget(ctx, ref)
	return v.Workspace.MaxAgents, err
}
func budgetReason(v sp.BudgetView, started, now time.Time) (string, time.Time) {
	var manual time.Time
	switch {
	case v.Workspace.DailyTokens > 0 && v.WorkspaceToday.Total >= v.Workspace.DailyTokens:
		return "workspace_daily", v.ResetAt
	case v.Agent.DailyTokens > 0 && v.AgentToday.Total >= v.Agent.DailyTokens:
		return "agent_daily", v.ResetAt
	case v.Agent.RunTokens > 0 && v.Run.Total >= v.Agent.RunTokens:
		return "run_tokens", manual
	case v.Agent.RunSeconds > 0 && !started.IsZero() && now.Sub(started) >= time.Duration(v.Agent.RunSeconds)*time.Second:
		return "run_seconds", manual
	}
	return "", manual
}
func (m *usageMeter) checkBudget(ctx context.Context, ref protocol.AgentRef) error {
	denied := errors.New("inference paused")
	if engine.BudgetPaused(ctx) {
		return denied
	}
	synced := m.flush(ctx, string(ref.WorkspaceID))
	v, err := m.budget(ctx, ref)
	if err != nil || (!synced && (v.Workspace.DailyTokens > 0 || v.Agent.DailyTokens > 0 || v.Agent.RunTokens > 0)) {
		engine.PauseBudget(ctx, "accounting_unavailable", time.Now().UTC().Add(15*time.Second))
		return denied
	}
	if reason, retry := budgetReason(v, engine.RunStarted(ctx), time.Now()); reason != "" {
		engine.PauseBudget(ctx, reason, retry)
		return denied
	}
	return nil
}
