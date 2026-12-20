package cliconfig_test

import (
	"os"
	"path/filepath"
	"slices"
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
    reasoning_effort: xhigh
    reasoning_efforts: [low, high, xhigh]
    context_window_tokens: 128000
    base_url: https://api.openai.com/v1
    api_key_env: OPENAI_API_KEY
  - id: deepseek
    provider: chat
    model: deepseek-chat
    context_window_tokens: 64000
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
	for id, want := range map[string]int64{"gpt": 128000, "deepseek": 64000} {
		profile, err := config.LLM(id)
		if err != nil || profile.ContextWindowTokens != want {
			t.Fatalf("%s: limit=%d, err=%v", id, profile.ContextWindowTokens, err)
		}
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
	if byID["gpt"].KeyPresent || byID["gpt"].APIKeyEnv != "OPENAI_API_KEY" || byID["gpt"].ReasoningEffort != "xhigh" {
		t.Fatalf("gpt = %+v", byID["gpt"])
	}
	if !slices.Equal(byID["gpt"].ReasoningEfforts, []string{"low", "high", "xhigh"}) || byID["deepseek"].ReasoningEfforts != nil {
		t.Fatalf("reasoning options not preserved per profile: %+v", byID)
	}
}

func TestLegacyProfiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	raw := `
provider: chat
chat:
  context_window_tokens: 64000
  model: deepseek-chat
  reasoning_effort: medium
  reasoning_efforts: [medium, high]
  api_key_env: DEEPSEEK_API_KEY
responses:
  model: gpt-test
  reasoning_effort: max
  reasoning_efforts: [max]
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
	if got := config.ActiveEndpoint().ContextWindowTokens; got != 64000 {
		t.Fatalf("legacy context window = %d", got)
	}
	if endpoint := config.ActiveEndpoint(); endpoint.ReasoningEffort != "medium" || !slices.Equal(endpoint.ReasoningEfforts, []string{"medium", "high"}) {
		t.Fatalf("legacy chat endpoint = %+v", endpoint)
	}
	if llm, err := config.LLM("responses"); err != nil || llm.ReasoningEffort != "max" || !slices.Equal(llm.ReasoningEfforts, []string{"max"}) {
		t.Fatalf("legacy Responses profile = %+v, %v", llm, err)
	}

	if len(config.Profiles()) != 2 {
		t.Fatalf("profiles = %+v", config.Profiles())
	}
}

func TestRejectsUnknownReasoningEffort(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	for _, raw := range []string{
		"llms:\n  - id: test\n    reasoning_effort: extra\n",
		"responses:\n  reasoning_effort: typo\n",
		"llms:\n  - id: test\n    reasoning_effort: max\n    reasoning_efforts: [low, high]\n",
		"chat:\n  reasoning_efforts: [low, typo]\n",
		"chat:\n  reasoning_efforts: [high, high]\n",
		"chat:\n  reasoning_effort: high\n  reasoning_efforts: []\n",
	} {
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := cliconfig.Read(path); err == nil {
			t.Fatalf("accepted unknown reasoning effort in %s", raw)
		}
	}
}

func TestRejectsNegativeContextWindow(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	for _, raw := range []string{"chat:\n  context_window_tokens: -1\n", "llms:\n  - id: test\n    context_window_tokens: -1\n"} {
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := cliconfig.Read(path); err == nil {
			t.Fatalf("accepted negative window for %s", raw)
		}
	}
}
