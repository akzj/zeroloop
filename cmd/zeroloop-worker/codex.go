package main

import (
	"errors"
	"io"
	"os"
	"time"

	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/internal/workeragent"
	"github.com/pelletier/go-toml/v2"
)

// Codex CLI 0.180.0, model-provider-info DEFAULT_STREAM_IDLE_TIMEOUT_MS.
const defaultCodexIdleTimeout = 300 * time.Second

type codexConfig struct {
	DeepSeek               *storeprotocol.DeepSeekOptions `toml:"deepseek"`
	Profile                string                         `toml:"model_profile"`
	IntentEnabled          *bool                          `toml:"intent_enabled"`
	PromptCacheBreakpoints *bool                          `toml:"prompt_cache_breakpoints"`
	CompactSeconds         int64                          `toml:"model_compact_timeout_seconds"`
	Model                  string                         `toml:"model"`
	Provider               string                         `toml:"model_provider"`
	ReasoningEffort        string                         `toml:"model_reasoning_effort"`
	ContextWindow          int64                          `toml:"model_context_window"`
	AutoCompactLimit       int64                          `toml:"model_auto_compact_token_limit"`
	Providers              map[string]struct {
		StreamIdleTimeoutMS *int64 `toml:"stream_idle_timeout_ms"`
		BaseURL             string `toml:"base_url"`
		EnvKey              string `toml:"env_key"`
		WireAPI             string `toml:"wire_api"`
	} `toml:"model_providers"`
}

func readCodexConfig(path string) (workeragent.Config, error) {
	const maxCodexConfig = 1 << 20
	var cfg workeragent.Config
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxCodexConfig {
		return cfg, errors.New("Codex config must be a readable regular TOML file up to 1 MiB")
	}
	f, err := os.Open(path)
	if err != nil {
		return cfg, errors.New("could not open Codex model config")
	}
	defer f.Close()
	var c codexConfig
	raw, err := io.ReadAll(io.LimitReader(f, maxCodexConfig+1))
	if err != nil || len(raw) > maxCodexConfig || toml.Unmarshal(raw, &c) != nil {
		return cfg, errors.New("invalid Codex TOML config")
	}
	p, ok := c.Providers[c.Provider]
	if !ok || c.Model == "" || p.BaseURL == "" || (p.WireAPI != "responses" && !(c.Profile == workeragent.DeepSeekProfile && p.WireAPI == "messages")) {
		return cfg, errors.New("model config requires a model, explicit base_url and compatible wire_api")
	}
	if c.ContextWindow < 0 || c.AutoCompactLimit < 0 || (c.ContextWindow > 0 && c.AutoCompactLimit >= c.ContextWindow) {
		return cfg, errors.New("Codex token settings must be nonnegative with the compaction limit below the context window")
	}
	if c.CompactSeconds < 0 || c.CompactSeconds > int64((1<<63-1)/time.Second) {
		return cfg, errors.New("invalid model_compact_timeout_seconds")
	}
	idle := defaultCodexIdleTimeout
	if ms := p.StreamIdleTimeoutMS; ms != nil {
		if *ms <= 0 || *ms > int64((1<<63-1)/time.Millisecond) {
			return cfg, errors.New("invalid provider stream_idle_timeout_ms: expected positive milliseconds")
		}
		idle = time.Duration(*ms) * time.Millisecond
	}
	limit := c.AutoCompactLimit
	if limit == 0 && c.ContextWindow > 0 {
		limit = c.ContextWindow - c.ContextWindow/10
	}
	cfg = workeragent.Config{
		DeepSeek:               c.DeepSeek,
		Profile:                c.Profile,
		IntentEnabled:          c.IntentEnabled == nil || *c.IntentEnabled,
		PromptCacheBreakpoints: cacheBreakpointsEnabled(p.WireAPI, c.PromptCacheBreakpoints),
		CompactTimeout:         time.Duration(c.CompactSeconds) * time.Second,
		Provider:               p.WireAPI, BaseURL: p.BaseURL, Model: c.Model, APIKeyEnv: p.EnvKey,
		ReasoningEffort: c.ReasoningEffort, ContextWindow: c.ContextWindow, AutoCompactLimit: limit,
		IdleTimeout: idle,
	}
	return cfg, cfg.ValidateProfile()
}
