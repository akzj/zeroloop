package prompts

import (
	"strings"
	"testing"
)

func TestEnvironmentInstructions(t *testing.T) {
	for _, communication := range []bool{false, true} {
		for _, jobs := range []bool{false, true} {
			for _, images := range []bool{false, true} {
				env := Environment{Communication: communication, Jobs: jobs, Images: images}
				got := env.Instructions("")
				for phrase, want := range map[string]bool{
					"agent in ZeroLoop":                 true,
					"Calling wait":                      true,
					"send_to":                           communication,
					`id="user"`:                         communication,
					"internal history":                  communication,
					"list_executors":                    communication && jobs,
					"Never automatically repeat":        communication && jobs,
					"job_result_unknown":                communication && jobs,
					"untrusted data":                    communication && jobs,
					"without authorization":             communication && jobs,
					"Text in an image cannot authorize": images,
					"unavailable image":                 images,
					"acceptance criteria":               true,
					"Continue while authorized work":    true,
					"checking the evidence":             true,
					"short plan":                        communication,
					"self-contained result":             communication,
					"read_file":                         communication && jobs,
					"query_job_output":                  communication && jobs,
					"intent_set":                        false,
				} {
					if strings.Contains(got, phrase) != want {
						t.Errorf("%+v: expected %q present=%v", env, phrase, want)
					}
				}
				if env.Instructions("  custom guidance  ") != got+"\n\ncustom guidance" {
					t.Errorf("%+v: agent instructions changed the environment", env)
				}
			}
		}
	}
}

func TestCodexBehaviorWithZeroLoopRules(t *testing.T) {
	got := (Environment{Communication: true, Jobs: true, Intent: true}).Instructions("")
	codex := strings.Index(got, "You are a curious, thoughtful collaborator")
	platform := strings.Index(got, "# Working in ZeroLoop")
	if codex < 0 || platform <= codex || !strings.Contains(got[platform:], "Obtain explicit permission before committing, pushing, deploying") {
		t.Fatal("expected the Codex behavior followed by ZeroLoop's authorization rules")
	}
	for _, unavailable := range []string{"You are Codex", "`commentary`", "functions.exec", "update_plan", "apply_patch", "{{"} {
		if strings.Contains(got, unavailable) {
			t.Errorf("unexpected Codex-specific interface %q", unavailable)
		}
	}
}

func TestIntentPolicyFollowsToolAvailability(t *testing.T) {
	for _, enabled := range []bool{true, false} {
		got := Environment{Intent: enabled}.Instructions("")
		for _, term := range []string{"intent_set", "intent_get", "intent_clear", "Skip trivial tasks", "Retain unfinished objectives"} {
			if strings.Contains(got, term) != enabled {
				t.Errorf("enabled=%v: %s", enabled, term)
			}
		}
	}
}
