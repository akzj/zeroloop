// Package cliconfig loads the agent-cli configuration.
package cliconfig

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

const (
	ProviderResponses = "responses"
	ProviderChat      = "chat"
)

type Endpoint struct {
	Model              string `toml:"model"`
	BaseURL            string `toml:"base_url"`
	APIKeyEnv          string `toml:"api_key_env"`
	BackgroundReceipts bool   `toml:"background_receipts"`
}

type Responses struct {
	Endpoint
	// RemoteStoreResponses enables store:true and previous_response_id.
	RemoteStoreResponses bool `toml:"remote_store_responses"`
}

type Chat struct {
	Endpoint
}

type Config struct {
	// Provider selects the model API: "responses" (default) or "chat"
	// (OpenAI-compatible Chat Completions, including DeepSeek).
	Provider  string    `toml:"provider"`
	Responses Responses `toml:"responses"`
	Chat      Chat      `toml:"chat"`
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
	return filepath.Join(dir, "zeroloop", "config.toml"), nil
}

func Read(path string) (Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read zeroloop config: %w", err)
	}
	var config Config
	if err := toml.Unmarshal(raw, &config); err != nil {
		return Config{}, fmt.Errorf("invalid TOML in zeroloop config")
	}
	if config.Provider == "" {
		config.Provider = ProviderResponses
	}
	if config.Provider != ProviderResponses && config.Provider != ProviderChat {
		return Config{}, fmt.Errorf("provider must be %q or %q", ProviderResponses, ProviderChat)
	}
	if err := validateEndpoint("responses", config.Responses.Endpoint); err != nil {
		return Config{}, err
	}
	if err := validateEndpoint("chat", config.Chat.Endpoint); err != nil {
		return Config{}, err
	}
	return config, nil
}

func validateEndpoint(section string, endpoint Endpoint) error {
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

func (c Config) ActiveEndpoint() Endpoint {
	if c.Provider == ProviderChat {
		return c.Chat.Endpoint
	}
	return c.Responses.Endpoint
}
