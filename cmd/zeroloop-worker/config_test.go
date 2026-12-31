package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWorkerRejectsLegacyModes(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"center"},
		{"-config", "unused"},
		{"infer", "-config", "unused"},
		{"connect"},
		{"serve"},
		{"run"},
		{"-base-url", "https://unused.test"},
		{"-url", "https://x", "-cert", "a", "-key", "b", "-ca", "c"},
	} {
		var stderr bytes.Buffer
		if code := run(t.Context(), args, &stderr); code != 2 {
			t.Fatalf("unexpected arguments accepted: %v, exit %d stderr=%q", args, code, stderr.String())
		}
	}
}

func TestWorkerConfigDefaultsAndStrictFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.json")
	write := func(raw string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"base_url":"https://model.example.test/v1","model":"fixture","ca_file":"model.pem"}`)
	c, err := readConfig(path)
	if err != nil || c.Provider != "chat" || c.PromptCacheBreakpoints || c.Timeout != time.Minute || c.CAFile != filepath.Join(filepath.Dir(path), "model.pem") {
		t.Fatalf("bad defaults: %+v %v", c, err)
	}
	for _, raw := range []string{
		`{"base_url":"https://model.example.test/v1","model":"fixture","api_key":"not-a-config-field"}`,
		`{"base_url":"https://model.example.test/v1","model":"fixture","timeout_seconds":0}`,
		`{"base_url":"https://model.example.test/v1","model":"fixture","timeout_seconds":241}`,
		`{"base_url":"https://model.example.test/v1","model":"fixture"} {}`,
		`{"model":"fixture"}`,
		strings.Repeat(" ", maxConfigBytes+1),
	} {
		write(raw)
		if _, err := readConfig(path); err == nil {
			t.Fatal("invalid Worker config accepted")
		}
	}
}

func TestWorkerReadsSelectedCodexModel(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	raw := `
model = "gpt-6.2-sol"
model_provider = "gateway"
model_reasoning_effort = "medium"
model_context_window = 272000
model_compact_timeout_seconds = 420

[model_providers.other]
base_url = "https://unused.example.test"

[model_providers.gateway]
base_url = "https://model.example.test/v1"
env_key = "FIXTURE_API_KEY"
wire_api = "responses"

[mcp_servers.fixture]
command = "unused"
`
	for _, tc := range []struct {
		prefix string
		limit  int64
	}{
		{"", 244800},
		{"model_auto_compact_token_limit = 240000\n", 240000},
	} {
		if err := os.WriteFile(path, []byte(tc.prefix+raw), 0600); err != nil {
			t.Fatal(err)
		}
		c, err := readConfig(path)
		if err != nil || c.Model != "gpt-6.2-sol" || c.Provider != "responses" ||
			c.BaseURL != "https://model.example.test/v1" || c.APIKeyEnv != "FIXTURE_API_KEY" ||
			c.ReasoningEffort != "medium" || c.AutoCompactLimit != tc.limit || c.ContextWindow != 272000 || c.CompactTimeout != 7*time.Minute || c.Timeout != 0 || c.IdleTimeout != 5*time.Minute {
			t.Fatalf("unexpected Codex config: %+v %v", c, err)
		}
	}
}

func TestIntentConfig(t *testing.T) {
	for _, format := range []string{"json", "toml"} {
		path := filepath.Join(t.TempDir(), "worker."+format)
		for _, custom := range []bool{false, true} {
			raw := `{"base_url":"https://example.test","model":"fixture","provider":"responses"`
			if custom {
				raw += `,"intent_enabled":false,"prompt_cache_breakpoints":false`
			}
			raw += "}"
			if format == "toml" {
				raw = "model='fixture'\nmodel_provider='m'\n"
				if custom {
					raw += "intent_enabled=false\nprompt_cache_breakpoints=false\n"
				}
				raw += "[model_providers.m]\nbase_url='https://example.test'\nwire_api='responses'\n"
			}
			if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			cfg, err := readConfig(path)
			if err != nil || cfg.IntentEnabled == custom || cfg.PromptCacheBreakpoints == custom {
				t.Fatal(format, custom, cfg, err)
			}
		}
	}
}

func TestCodexIdleTimeout(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.toml")
	const base = `model="fixture"
model_provider="selected"
[model_providers.other]
stream_idle_timeout_ms=42
[model_providers.selected]
wire_api="responses"
base_url="https://example.test/v1"
`
	for _, tc := range []struct {
		ms   string
		want time.Duration
	}{
		{"", 300 * time.Second}, {"350123", 350123 * time.Millisecond}, {"1", time.Millisecond}, {"0", 0}, {"-1", 0}, {"9223372036855", 0},
	} {
		raw := base
		if tc.ms != "" {
			raw += "stream_idle_timeout_ms=" + tc.ms + "\n"
		}
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := readConfig(path)
		if (err != nil) != (tc.want == 0) || cfg.IdleTimeout != tc.want || cfg.Timeout != 0 {
			t.Fatalf("ms=%q: idle=%v total=%v err=%v", tc.ms, cfg.IdleTimeout, cfg.Timeout, err)
		}
	}
}

func TestDeepSeekConfig(t *testing.T) {
	fixture := filepath.Join(t.TempDir(), "model.toml")
	const config = `model_profile = "deepseek"
model = "deepseek-v4-flash"
model_provider = "test"
model_reasoning_effort = "high"
model_auto_compact_token_limit = 200000
[model_providers.test]
base_url = "https://model.example.test/v1/"
wire_api = "messages"
`
	if err := os.WriteFile(fixture, []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	c, err := readConfig(fixture)
	if err != nil || c.Profile != "deepseek" || c.Provider != "messages" || c.Model != "deepseek-v4-flash" || c.BaseURL != "https://model.example.test/v1/" || c.ReasoningEffort != "high" || c.PromptCacheBreakpoints || !c.IntentEnabled || c.AutoCompactLimit != 200000 {
		t.Fatalf("DeepSeek config: %v", err)
	}
	path := filepath.Join(t.TempDir(), "model.json")
	for _, row := range []struct {
		profile, provider, effort string
		ok                        bool
	}{
		{"deepseek", "messages", "off", true}, {"deepseek", "messages", "max", true}, {"deepseek", "messages", "low", true}, {"deepseek", "messages", "xhigh", false}, {"deepseek", "responses", "high", false}, {"codex", "responses", "high", true}, {"codex", "messages", "high", false}, {"unknown", "messages", "", false},
	} {
		raw := `{"model":"alias","base_url":"https://example.test","model_profile":"` + row.profile + `","provider":"` + row.provider + `","model_reasoning_effort":"` + row.effort + `"}`
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := readConfig(path)
		if (err == nil) != row.ok || row.ok && (got.Profile != row.profile || got.ReasoningEffort != row.effort) {
			t.Errorf("profile %v: %v", row, err)
		}
	}
}

func TestDeepSeekOptionsInConfig(t *testing.T) {
	for name, body := range map[string]string{
		"profile.json": `{"model_profile":"deepseek","model":"deepseek-flash","provider":"messages","base_url":"https://example.com/v1","deepseek":{"temperature":0,"image_input":true,"max_tokens":1234}}`,
		"profile.toml": `model_profile="deepseek"
model="deepseek-flash"
model_provider="ds"
[deepseek]
temperature=0.0
image_input=true
max_tokens=1234
[model_providers.ds]
base_url="https://example.com/v1"
wire_api="messages"`,
	} {
		file := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		c, err := readConfig(file)
		if err != nil || c.DeepSeek == nil || c.DeepSeek.MaxTokens != 1234 || c.DeepSeek.ImageInput == nil || !*c.DeepSeek.ImageInput || c.DeepSeek.Temperature == nil || *c.DeepSeek.Temperature != 0 {
			t.Fatal(name, err)
		}
	}
}
