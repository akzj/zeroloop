package workeragent

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/akzj/zeroloop/internal/llmcatalog"
	sp "github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/pkg/engine"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
)

// Adapters share immutable transport configuration. The credential is scoped
// to one request chain, including its retries and any compaction subcalls.
type tenantKey struct{}
type boundTransport struct {
	http.RoundTripper
	model string
}

func (t boundTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	b, ok := req.Context().Value(tenantKey{}).(sp.ModelBinding)
	if !ok || b.Model != t.model || b.APIKey == "" {
		return nil, errors.New("missing model binding")
	}
	r := req.Clone(req.Context())
	switch t.model {
	case sp.AstraModel:
		r.Header.Set("Authorization", "Bearer "+b.APIKey)
	case sp.DeepSeekFlashModel:
		r.Header.Set("x-api-key", b.APIKey)
	default:
		return nil, errors.New("unsupported adapter")
	}
	return t.RoundTripper.RoundTrip(r)
}
func (t boundTransport) CloseIdleConnections() {
	if c, ok := t.RoundTripper.(interface{ CloseIdleConnections() }); ok {
		c.CloseIdleConnections()
	}
}

type adapter struct {
	model  engine.Model
	update engine.UpdateContext
	close  func()
}
type modelRouter struct {
	catalog  llmcatalog.Catalog
	meter    *usageMeter
	adapters map[string]adapter
	minAuto  int64
}

func (r *modelRouter) close() {
	for _, v := range r.adapters {
		v.close()
	}
}
func sessionModel(c Config) (engine.Model, engine.UpdateContext, func(), error) {
	if !c.RouteProfiles {
		return directModel(c)
	}
	if c.meter == nil {
		return nil, nil, nil, errors.New("profile routing requires Center accounting")
	}
	r := &modelRouter{catalog: c.Catalog, meter: c.meter, adapters: map[string]adapter{}}
	add := func(id string, cfg Config) error {
		if v := cfg.AutoCompactLimit; v > 0 && (r.minAuto == 0 || v < r.minAuto) {
			r.minAuto = v
		}
		m, u, closeModel, err := directModel(cfg)
		if err != nil {
			return err
		}
		r.adapters[id] = adapter{m, u, closeModel}
		return nil
	}
	if c.Model != "" {
		if err := add("", c); err != nil {
			return nil, nil, nil, err
		}
	}
	for id, p := range c.Catalog {
		cfg := c
		cfg.Model, cfg.BaseURL, cfg.APIKeyEnv, cfg.CAFile = id, p.BaseURL, "", p.CAFile
		cfg.bound = true
		cfg.ContextWindow, cfg.AutoCompactLimit, cfg.ReasoningEffort = p.ContextWindow, p.AutoCompact, p.Effort
		cfg.Timeout, cfg.IdleTimeout, cfg.CompactTimeout = 0, 5*time.Minute, 5*time.Minute
		switch id {
		case sp.AstraModel:
			cfg.Profile, cfg.Provider, cfg.PromptCacheBreakpoints = "codex", "responses", true
		case sp.DeepSeekFlashModel:
			cfg.Profile, cfg.Provider, cfg.PromptCacheBreakpoints = DeepSeekProfile, "messages", false
		default:
			r.close()
			return nil, nil, nil, errors.New("unsupported model")
		}
		if err := add(id, cfg); err != nil {
			r.close()
			return nil, nil, nil, err
		}
	}
	if len(r.adapters) == 0 {
		return nil, nil, nil, errors.New("no model configured")
	}
	return r, r.update, r.close, nil
}
func (r *modelRouter) resolve(ctx context.Context, ref engine.AgentRef) (context.Context, adapter, error) {
	var b sp.ModelBinding
	err := r.meter.post(ctx, "/v1/llm-binding", sp.ChatRef{WorkspaceID: string(ref.WorkspaceID), AgentID: string(ref.AgentID)}, &b)
	if err != nil {
		return ctx, adapter{}, &modelTransportError{err}
	}
	target, ok := r.adapters[b.Model]
	if !ok || b.Legacy != (b.Model == "") || (!b.Legacy && (b.APIKey == "" || b.BaseURL != r.catalog[b.Model].BaseURL)) {
		return ctx, adapter{}, errors.New("unavailable LLM profile")
	}
	if !b.Legacy {
		ctx = context.WithValue(ctx, tenantKey{}, b)
	}
	return ctx, target, nil
}
func (r *modelRouter) Generate(ctx context.Context, in engine.ModelInput) (engine.ModelOutput, error) {
	ctx, a, err := r.resolve(ctx, in.Agent)
	if err != nil {
		return engine.ModelOutput{}, err
	}
	out, err := a.model.Generate(ctx, in)
	if b, ok := ctx.Value(tenantKey{}).(sp.ModelBinding); ok && out.Usage != nil {
		out.Usage.Model = b.Model
	}
	return out, err
}
func (r *modelRouter) update(ctx context.Context, in engine.ModelInput, u *modelcontext.Usage, apply func(string, []history.Seq) error) {
	// Below every configured threshold, avoid fetching any credential for the hook.
	if !in.ManualCompact && (r.minAuto == 0 || u.TotalTokens < r.minAuto) {
		return
	}
	ctx, a, err := r.resolve(ctx, in.Agent)
	if err != nil {
		slog.Warn("worker.compact_binding_unavailable", "workspace_id", in.Agent.WorkspaceID, "agent_id", in.Agent.AgentID)
		return
	}
	if a.update != nil {
		a.update(ctx, in, u, apply)
	}
}
