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

type Responses struct {
	Model              string `toml:"model"`
	BaseURL            string `toml:"base_url"`
	APIKeyEnv          string `toml:"api_key_env"`
	BackgroundReceipts bool   `toml:"background_receipts"`
}

type Config struct {
	Responses Responses `toml:"responses"`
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
	if base := config.Responses.BaseURL; base != "" {
		endpoint, err := url.Parse(base)
		if err != nil || endpoint.Scheme != "https" || endpoint.Hostname() == "" ||
			endpoint.User != nil || endpoint.RawQuery != "" || endpoint.Fragment != "" {
			return Config{}, fmt.Errorf("responses.base_url must be an HTTPS API base URL without credentials, query, or fragment")
		}
	}
	if key := config.Responses.APIKeyEnv; strings.ContainsAny(key, "=\x00\r\n") {
		return Config{}, fmt.Errorf("responses.api_key_env must be an environment variable name")
	}
	return config, nil
}
