package workeragent

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/akzj/zeroloop/internal/llmcatalog"
	sp "github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/internal/workeragent/modelinput"
	"github.com/akzj/zeroloop/pkg/engine"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
)

// Credentials are scoped to the current request chain, including compaction.
type tenantKey struct{}
type boundTransport struct {
	http.RoundTripper
	model, provider, baseURL string
}

func (t boundTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	b, ok := req.Context().Value(tenantKey{}).(sp.ModelBinding)
	if !ok || b.Model != t.model || (b.WireAPI != "" && b.WireAPI != t.provider) || b.APIKey == "" || strings.TrimRight(b.BaseURL, "/") != t.baseURL || !strings.HasPrefix(req.URL.String(), t.baseURL+"/") {
		return nil, errors.New("missing model binding")
	}
	r := req.Clone(req.Context())
	switch t.provider {
	case "responses", "chat":
		r.Header.Set("Authorization", "Bearer "+b.APIKey)
	case "messages":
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
type customRouteKey struct {
	model, wire, baseURL, preset string
	settings                     string
}

const maxCustomRoutes = 32

type modelRouter struct {
	lastSkills sync.Map // engine.AgentRef -> release used by last successful inference
	config     Config
	catalog    llmcatalog.Catalog
	meter      *usageMeter
	adapters   map[string]adapter
	minAuto    int64
	mu         sync.Mutex
	custom     map[customRouteKey]adapter
	customSeq  []customRouteKey
}

func (r *modelRouter) close() {
	for _, v := range r.adapters {
		v.close()
	}
	r.mu.Lock()
	cached := r.custom
	r.custom, r.customSeq = nil, nil
	r.mu.Unlock()
	for _, v := range cached {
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
	r := &modelRouter{config: c, catalog: c.Catalog, meter: c.meter, adapters: map[string]adapter{}}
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
		cfg := profileConfig(c, p, id)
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
func profileConfig(c Config, p llmcatalog.Entry, model string) Config {
	c.Model, c.BaseURL, c.APIKeyEnv, c.CAFile = model, p.BaseURL, "", p.CAFile
	c.bound = true
	c.DeepSeek = p.DeepSeek
	c.ContextWindow, c.AutoCompactLimit, c.ReasoningEffort = p.ContextWindow, p.AutoCompact, p.Effort
	c.Timeout, c.IdleTimeout, c.CompactTimeout = 0, 5*time.Minute, 5*time.Minute
	if sp.IsDeepSeekModel(p.Model) {
		c.Profile, c.Provider, c.PromptCacheBreakpoints = DeepSeekProfile, "messages", false
	} else {
		c.Profile, c.Provider, c.PromptCacheBreakpoints = "codex", "responses", true
	}
	return c
}

// User-selected routes reuse a bounded per-route adapter cache. The credential
// still comes from the request context, so key rotation and per-agent isolation
// are enforced on every request.
func (r *modelRouter) customConfig(b sp.ModelBinding) (Config, error) {
	p := sp.LLMProfile{ModelSettings: b.ModelSettings, Model: b.Model, Preset: b.Preset, WireAPI: b.WireAPI}
	if b.WireAPI != "" {
		p.BaseURL = b.BaseURL
	}
	if len(r.catalog) == 0 || !p.ValidRoute() {
		return Config{}, errors.New("invalid profile route")
	}
	entry := r.catalog[p.CatalogKey()]
	if p.BaseURL == "" && (entry.Model == "" || entry.BaseURL != b.BaseURL) {
		return Config{}, errors.New("unavailable preset")
	}
	cfg := profileConfig(r.config, entry, b.Model)
	if p.BaseURL != "" {
		cfg.checkEndpoint = true
		cfg.DeepSeek = b.DeepSeek
		cfg.ContextWindow, cfg.AutoCompactLimit, cfg.ReasoningEffort = b.ContextWindow, b.AutoCompact, b.Effort
		cfg.BaseURL, cfg.Provider, cfg.Profile, cfg.PromptCacheBreakpoints = p.BaseURL, p.WireAPI, "", false
		switch p.WireAPI {
		case "messages":
			cfg.Profile = DeepSeekProfile
		case "responses":
			cfg.Profile = "codex"
		}
		// Older saved profiles carry a preset identifier. It never grants
		// network access. New profiles carry the actual editable settings.
		if b.Preset != "" && !r.catalog.MatchesPreset(b.Preset, b.BaseURL, b.WireAPI) {
			return Config{}, errors.New("profile endpoint mismatch")
		}
		if id := r.catalog.Match(b.BaseURL, b.WireAPI); id != "" {
			cfg.CAFile = r.catalog[id].CAFile
			cfg.PromptCacheBreakpoints = b.WireAPI == "responses"
		}
	}
	return cfg, nil
}

func customRoute(b sp.ModelBinding) customRouteKey {
	// Cache settings by value, never by pointer identity or API key.
	settings, _ := json.Marshal(b.ModelSettings)
	return customRouteKey{b.Model, b.WireAPI, b.BaseURL, b.Preset, string(settings)}
}

func (r *modelRouter) customAdapter(b sp.ModelBinding) (adapter, error) {
	key := customRoute(b)
	r.mu.Lock()
	cached, ok := r.custom[key]
	r.mu.Unlock()
	if ok {
		return cached, nil
	}
	cfg, err := r.customConfig(b)
	if err != nil {
		return adapter{}, err
	}
	m, u, closeModel, err := directModel(cfg)
	if err != nil {
		return adapter{}, err
	}
	next := adapter{model: m, update: u, close: closeModel}
	r.mu.Lock()
	if existing, ok := r.custom[key]; ok {
		r.mu.Unlock()
		closeModel()
		return existing, nil
	}
	if r.custom == nil {
		r.custom = make(map[customRouteKey]adapter)
	}
	var evicted adapter
	if len(r.custom) >= maxCustomRoutes {
		oldest := r.customSeq[0]
		r.customSeq = r.customSeq[1:]
		evicted = r.custom[oldest]
		delete(r.custom, oldest)
	}
	r.custom[key] = next
	r.customSeq = append(r.customSeq, key)
	r.mu.Unlock()
	if evicted.close != nil {
		evicted.close()
	}
	return next, nil
}

func (r *modelRouter) resolve(ctx context.Context, ref engine.AgentRef) (context.Context, adapter, error) {
	var b sp.ModelBinding
	err := r.meter.post(ctx, "/v1/llm-binding", sp.ChatRef{WorkspaceID: string(ref.WorkspaceID), AgentID: string(ref.AgentID)}, &b)
	if err != nil {
		return ctx, adapter{}, &modelTransportError{err}
	}
	if b == (sp.ModelBinding{Legacy: true}) {
		if a, ok := r.adapters[""]; ok {
			return ctx, a, nil
		}
	} else if !b.Legacy && b.Model != "" && b.APIKey != "" {
		ctx = context.WithValue(ctx, tenantKey{}, b)
		if b.WireAPI != "" || b.Preset != "" {
			a, err := r.customAdapter(b)
			return ctx, a, err
		}
		if a, ok := r.adapters[b.Model]; ok && b.BaseURL == r.catalog[b.Model].BaseURL {
			return ctx, a, nil
		}
	}
	return ctx, adapter{}, errors.New("unavailable LLM profile")
}
func (r *modelRouter) Generate(ctx context.Context, in engine.ModelInput) (engine.ModelOutput, error) {
	ctx, a, err := r.resolve(ctx, in.Agent)
	if err != nil {
		return engine.ModelOutput{}, err
	}
	b, bound := ctx.Value(tenantKey{}).(sp.ModelBinding)
	if bound && in.ModelStateVersion != b.BindingVersion {
		// Keep shared history, but never replay another profile's private
		// continuation, signatures or encrypted reasoning to this endpoint.
		in.ModelState = nil
	}
	ctx = modelinput.WithSkill(ctx, inferenceSkill(b, in.SourceEventID))
	out, err := a.model.Generate(ctx, in)
	if err == nil {
		if b.SkillRelease != "" && b.SystemSkill != "" {
			r.lastSkills.Store(in.Agent, b.SkillRelease)
		} else {
			r.lastSkills.Delete(in.Agent)
		}
	}
	if bound {
		out.ModelStateVersion = b.BindingVersion
	}
	if bound && out.Usage != nil {
		out.Usage.Model = b.Model
		if b.Preset != "" || b.WireAPI != "" {
			e := r.catalog[b.Preset]
			if b.WireAPI != "" {
				out.Usage.Limits = &modelcontext.ContextLimits{Window: b.ContextWindow, AutoCompact: b.AutoCompact}
			} else {
				out.Usage.Limits = &modelcontext.ContextLimits{Window: e.ContextWindow, AutoCompact: e.AutoCompact}
			}
		}
	}
	return out, err
}
func (r *modelRouter) update(ctx context.Context, in engine.ModelInput, u *modelcontext.Usage, apply func(string, []history.Seq) error) {
	// Below every configured threshold, avoid fetching any credential for the hook.
	threshold := r.minAuto
	if u.Limits != nil {
		threshold = u.Limits.AutoCompact
	}
	if !in.ManualCompact && (threshold == 0 || u.TotalTokens < threshold) {
		return
	}
	ctx, a, err := r.resolve(ctx, in.Agent)
	if err != nil {
		slog.Warn("worker.compact_binding_unavailable", "workspace_id", in.Agent.WorkspaceID, "agent_id", in.Agent.AgentID)
		return
	}
	if b, ok := ctx.Value(tenantKey{}).(sp.ModelBinding); ok && in.ModelStateVersion != b.BindingVersion {
		in.ModelState = nil
		if !in.ManualCompact {
			return
		} // usage was measured against the previous route
	}
	if a.update != nil {
		a.update(ctx, in, u, apply)
	}
}

func inferenceSkill(b sp.ModelBinding, source string) modelinput.Skill {
	skill := modelinput.Skill{Text: b.SystemSkill, CanDelegate: b.CanDelegate, CanMessageParent: b.CanMessageParent}
	if skill.Text != "" && !b.CanDelegate {
		// Routing is per activation. The underlying skill and permissions are stable.
		if strings.HasPrefix(source, "task:") {
			skill.Text += "\n<reply-routing>Delegated work. The final answer is submitted for automatic delivery to the parent. Exclude private user information.</reply-routing>"
		} else {
			skill.Text += "\n<reply-routing>Respond directly to the user. No automatic forwarding. Send only a necessary coordination update if authorized and consistent with the user's privacy instructions.</reply-routing>"
		}
	}
	return skill
}
