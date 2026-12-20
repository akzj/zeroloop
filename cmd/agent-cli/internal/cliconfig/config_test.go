package cliconfig_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/akzj/zeroloop/cmd/agent-cli/internal/cliconfig"
)

func TestProfilesFromNamedLLMs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	raw := `
default_llm: deepseek
llms:
  - id: gpt
    provider: responses
    model: gpt-test
    base_url: https://api.openai.com/v1
    api_key_env: OPENAI_API_KEY
  - id: deepseek
    provider: chat
    model: deepseek-chat
    base_url: https://api.deepseek.com
    api_key_env: DEEPSEEK_API_KEY
`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DEEPSEEK_API_KEY", "secret")
	t.Setenv("OPENAI_API_KEY", "")
	config, err := cliconfig.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if config.ResolveDefaultLLMID() != "deepseek" {
		t.Fatalf("default = %q", config.ResolveDefaultLLMID())
	}
	summaries := config.Summaries()
	if len(summaries) != 2 {
		t.Fatalf("summaries = %+v", summaries)
	}
	byID := map[string]cliconfig.LLMSummary{}
	for _, s := range summaries {
		byID[s.ID] = s
	}
	if byID["deepseek"].Provider != "chat" || !byID["deepseek"].KeyPresent || !byID["deepseek"].Default {
		t.Fatalf("deepseek = %+v", byID["deepseek"])
	}
	if byID["gpt"].KeyPresent || byID["gpt"].APIKeyEnv != "OPENAI_API_KEY" {
		t.Fatalf("gpt = %+v", byID["gpt"])
	}
}

func TestLegacyProfiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	raw := `
provider: chat
chat:
  model: deepseek-chat
  api_key_env: DEEPSEEK_API_KEY
responses:
  model: gpt-test
  api_key_env: OPENAI_API_KEY
`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	config, err := cliconfig.Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if config.ResolveDefaultLLMID() != "chat" {
		t.Fatalf("default = %q", config.ResolveDefaultLLMID())
	}
	if len(config.Profiles()) != 2 {
		t.Fatalf("profiles = %+v", config.Profiles())
	}
}
