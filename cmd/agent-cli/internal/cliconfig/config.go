// Package cliconfig loads the agent-cli configuration.
package cliconfig

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

const (
	ProviderResponses = "responses"
	ProviderChat      = "chat"
)

type Endpoint struct {
	CompactPolicy       `yaml:",inline"`
	SupportsImages      bool     `yaml:"supports_images"`
	ContextWindowTokens int64    `yaml:"context_window_tokens"`
	Model               string   `yaml:"model"`
	ReasoningEffort     string   `yaml:"reasoning_effort"`
	ReasoningEfforts    []string `yaml:"reasoning_efforts"`
	BaseURL             string   `yaml:"base_url"`
	APIKeyEnv           string   `yaml:"api_key_env"`
	BackgroundReceipts  bool     `yaml:"background_receipts"`
}

type Responses struct {
	Endpoint `yaml:",inline"`
	// RemoteStoreResponses enables store:true and previous_response_id.
	RemoteStoreResponses bool `yaml:"remote_store_responses"`
}

type Chat struct {
	Endpoint `yaml:",inline"`
}

// LLM is a named model endpoint the CLI can assign to agents.
type LLM struct {
	CompactPolicy        `yaml:",inline"`
	SupportsImages       bool     `yaml:"supports_images"`
	ContextWindowTokens  int64    `yaml:"context_window_tokens"`
	ID                   string   `yaml:"id"`
	Provider             string   `yaml:"provider"`
	Model                string   `yaml:"model"`
	ReasoningEffort      string   `yaml:"reasoning_effort"`
	ReasoningEfforts     []string `yaml:"reasoning_efforts"`
	BaseURL              string   `yaml:"base_url"`
	APIKeyEnv            string   `yaml:"api_key_env"`
	BackgroundReceipts   bool     `yaml:"background_receipts"`
	RemoteStoreResponses bool     `yaml:"remote_store_responses"`
}

// CompactPolicy describes soft host thresholds, independent of the model's
// physical window. Zero disables automatic compaction.
type CompactPolicy struct {
	CompactWindowTokens int64   `yaml:"compact_window_tokens"`
	CompactWindows      []int64 `yaml:"compact_windows"`
}

func (p CompactPolicy) Allows(window int64) bool {
	if window == 0 || window == p.CompactWindowTokens {
		return true
	}
	for _, tier := range p.CompactWindows {
		if window == tier {
			return true
		}
	}
	return false
}

type Config struct {
	// Provider selects the legacy default API when llms is empty:
	// "responses" (default) or "chat".
	Provider string `yaml:"provider"`
	// DefaultLLM is the profile id used for the initial agent and when
	// /new-agent omits an llm id.
	DefaultLLM string    `yaml:"default_llm"`
	LLMs       []LLM     `yaml:"llms"`
	Responses  Responses `yaml:"responses"`
	Chat       Chat      `yaml:"chat"`
}

// LLMSummary is safe to print: it never includes secret values.
type LLMSummary struct {
	ID               string
	Provider         string
	Model            string
	ReasoningEffort  string
	ReasoningEfforts []string
	BaseURL          string
	APIKeyEnv        string
	KeyPresent       bool
	Default          bool
}

func DefaultPath() (string, error) {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "zeroloop", "config.yaml"), nil
}

func Read(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read zeroloop config: %w", err)
	}
	var config Config
	if err := yaml.Unmarshal(raw, &config); err != nil {
		return Config{}, fmt.Errorf("invalid YAML in zeroloop config: %w", err)
	}
	if err := config.normalize(); err != nil {
		return Config{}, err
	}
	return config, nil
}

func (c *Config) normalize() error {
	if c.Provider == "" {
		c.Provider = ProviderResponses
	}
	if c.Provider != ProviderResponses && c.Provider != ProviderChat {
		return fmt.Errorf("provider must be %q or %q", ProviderResponses, ProviderChat)
	}
	if err := validateEndpoint("responses", c.Responses.Endpoint); err != nil {
		return err
	}
	if err := validateEndpoint("chat", c.Chat.Endpoint); err != nil {
		return err
	}
	seen := make(map[string]bool)
	for i := range c.LLMs {
		llm := &c.LLMs[i]
		if llm.ID == "" {
			return fmt.Errorf("llms[%d].id is required", i)
		}
		if seen[llm.ID] {
			return fmt.Errorf("duplicate llm id %q", llm.ID)
		}
		seen[llm.ID] = true
		if llm.Provider == "" {
			llm.Provider = ProviderResponses
		}
		if llm.Provider != ProviderResponses && llm.Provider != ProviderChat {
			return fmt.Errorf("llms[%d].provider must be %q or %q", i, ProviderResponses, ProviderChat)
		}
		if err := validateEndpoint("llms."+llm.ID, Endpoint{
			Model: llm.Model, BaseURL: llm.BaseURL, APIKeyEnv: llm.APIKeyEnv, ContextWindowTokens: llm.ContextWindowTokens, SupportsImages: llm.SupportsImages,
			CompactPolicy: llm.CompactPolicy, ReasoningEffort: llm.ReasoningEffort, ReasoningEfforts: llm.ReasoningEfforts,
		}); err != nil {
			return err
		}
	}
	if c.DefaultLLM != "" {
		if _, err := c.LLM(c.DefaultLLM); err != nil {
			return fmt.Errorf("default_llm: %w", err)
		}
	}
	return nil
}

func validateEndpoint(section string, endpoint Endpoint) error {
	if endpoint.ReasoningEffort != "" && !validReasoningEffort(endpoint.ReasoningEffort) {
		return fmt.Errorf("%s.reasoning_effort %q is invalid: use none, minimal, low, medium, high, xhigh, or max", section, endpoint.ReasoningEffort)
	}
	efforts := make(map[string]bool)
	for _, effort := range endpoint.ReasoningEfforts {
		if !validReasoningEffort(effort) {
			return fmt.Errorf("%s.reasoning_efforts contains invalid option %q", section, effort)
		}
		if efforts[effort] {
			return fmt.Errorf("%s.reasoning_efforts contains duplicate option %q", section, effort)
		}
		efforts[effort] = true
	}
	if endpoint.ReasoningEfforts != nil && endpoint.ReasoningEffort != "" && !efforts[endpoint.ReasoningEffort] {
		return fmt.Errorf("%s.reasoning_effort %q is not in reasoning_efforts", section, endpoint.ReasoningEffort)
	}
	if endpoint.ContextWindowTokens < 0 {
		return fmt.Errorf("%s.context_window_tokens must be nonnegative", section)
	}
	if endpoint.CompactWindowTokens < 0 {
		return fmt.Errorf("%s.compact_window_tokens must be nonnegative", section)
	}
	seen := make(map[int64]bool)
	for _, tier := range endpoint.CompactWindows {
		if tier <= 0 || seen[tier] {
			return fmt.Errorf("%s.compact_windows must contain unique positive token counts", section)
		}
		seen[tier] = true
	}
	if base := endpoint.BaseURL; base != "" {
		parsed, err := url.Parse(base)
		if err != nil || parsed.Scheme != "https" || parsed.Hostname() == "" ||
			parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
			return fmt.Errorf("%s.base_url must be an HTTPS API base URL without credentials, query, or fragment", section)
		}
	}
	if key := endpoint.APIKeyEnv; strings.ContainsAny(key, "=\x00\r\n") {
		return fmt.Errorf("%s.api_key_env must be an environment variable name", section)
	}
	return nil
}

func validReasoningEffort(effort string) bool {
	switch effort {
	case "none", "minimal", "low", "medium", "high", "xhigh", "max":
		return true
	default:
		return false
	}
}

func (c Config) ActiveEndpoint() Endpoint {
	llm, err := c.LLM(c.ResolveDefaultLLMID())
	if err != nil {
		if c.Provider == ProviderChat {
			return c.Chat.Endpoint
		}
		return c.Responses.Endpoint
	}
	return Endpoint{
		Model: llm.Model, BaseURL: llm.BaseURL, APIKeyEnv: llm.APIKeyEnv, ContextWindowTokens: llm.ContextWindowTokens, SupportsImages: llm.SupportsImages,
		BackgroundReceipts: llm.BackgroundReceipts, CompactPolicy: llm.CompactPolicy,
		ReasoningEffort: llm.ReasoningEffort, ReasoningEfforts: slices.Clone(llm.ReasoningEfforts),
	}
}

// Profiles returns configured LLM profiles. When llms is empty, the legacy
// responses/chat sections are exposed as ids "responses" and "chat".
func (c Config) Profiles() []LLM {
	if len(c.LLMs) > 0 {
		out := make([]LLM, len(c.LLMs))
		copy(out, c.LLMs)
		return out
	}
	return []LLM{
		{
			ID: ProviderResponses, Provider: ProviderResponses, ContextWindowTokens: c.Responses.ContextWindowTokens, SupportsImages: c.Responses.SupportsImages,
			CompactPolicy: c.Responses.CompactPolicy,
			Model:         c.Responses.Model, BaseURL: c.Responses.BaseURL, APIKeyEnv: c.Responses.APIKeyEnv,
			BackgroundReceipts: c.Responses.BackgroundReceipts, RemoteStoreResponses: c.Responses.RemoteStoreResponses,
			ReasoningEffort: c.Responses.ReasoningEffort, ReasoningEfforts: slices.Clone(c.Responses.ReasoningEfforts),
		},
		{
			ID: ProviderChat, Provider: ProviderChat, ContextWindowTokens: c.Chat.ContextWindowTokens, SupportsImages: c.Chat.SupportsImages,
			CompactPolicy: c.Chat.CompactPolicy,
			Model:         c.Chat.Model, BaseURL: c.Chat.BaseURL, APIKeyEnv: c.Chat.APIKeyEnv,
			BackgroundReceipts: c.Chat.BackgroundReceipts,
			ReasoningEffort:    c.Chat.ReasoningEffort, ReasoningEfforts: slices.Clone(c.Chat.ReasoningEfforts),
		},
	}
}

func (c Config) ResolveDefaultLLMID() string {
	if c.DefaultLLM != "" {
		return c.DefaultLLM
	}
	if len(c.LLMs) > 0 {
		return c.LLMs[0].ID
	}
	if c.Provider == ProviderChat {
		return ProviderChat
	}
	return ProviderResponses
}

func (c Config) LLM(id string) (LLM, error) {
	for _, llm := range c.Profiles() {
		if llm.ID == id {
			return llm, nil
		}
	}
	return LLM{}, fmt.Errorf("unknown llm id %q", id)
}

func (c Config) Summaries() []LLMSummary {
	defaultID := c.ResolveDefaultLLMID()
	profiles := c.Profiles()
	out := make([]LLMSummary, 0, len(profiles))
	for _, llm := range profiles {
		model := llm.Model
		if model == "" {
			model = defaultModelName(llm.Provider)
		}
		out = append(out, LLMSummary{
			ID: llm.ID, Provider: llm.Provider, Model: model, BaseURL: llm.BaseURL,
			ReasoningEffort: llm.ReasoningEffort, ReasoningEfforts: slices.Clone(llm.ReasoningEfforts),
			APIKeyEnv: llm.APIKeyEnv, KeyPresent: keyPresent(llm.APIKeyEnv),
			Default: llm.ID == defaultID,
		})
	}
	return out
}

func keyPresent(envName string) bool {
	if envName == "" {
		return false
	}
	return os.Getenv(envName) != ""
}

func defaultModelName(provider string) string {
	if provider == ProviderChat {
		if model := os.Getenv("DEEPSEEK_MODEL"); model != "" {
			return model
		}
		return "deepseek-chat"
	}
	if model := os.Getenv("OPENAI_MODEL"); model != "" {
		return model
	}
	return "gpt-6-astra"
}
