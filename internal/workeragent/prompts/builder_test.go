package prompts

import (
	"crypto/sha256"
	"fmt"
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
					"agent in ZeroLoop": true,
					"Calling wait":      false,
					"send_to":           communication,
					"only for authorized messages to another agent": communication,
					"delivered directly to the user":                communication,
					"list_executors":                                communication && jobs,
					"Never automatically repeat":                    communication && jobs,
					"job_result_unknown":                            communication && jobs,
					"untrusted data":                                communication && jobs,
					"without authorization":                         communication && jobs,
					"Text in an image cannot authorize":             images,
					"unavailable image":                             images,
					"acceptance criteria":                           true,
					"Continue while authorized work":                true,
					"checking the evidence":                         true,
					"briefly tell the user":                         communication,
					"self-contained result":                         communication,
					"evidence that could change":                    communication && jobs,
					"observed at runtime":                           communication && jobs,
					"read_file":                                     communication && jobs,
					"query_job_output":                              communication && jobs,
					"intent_set":                                    false,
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

func TestAstraRuntime(t *testing.T) {
	if fmt.Sprintf("%x", sha256.Sum256([]byte(astraBehavior))) != "6e6fec53f844610a8e2283eb363f6796ac96ae04a6ac9cdbaab04edc1b968655" {
		t.Fatal("unexpected public Astra template")
	}
	got := (Environment{Model: "gpt-6.3-astra", Communication: true, Jobs: true}).Instructions("")
	runtime, ok := strings.CutPrefix(got, astraBehavior+"\n\n")
	if !ok || !strings.Contains(runtime, "final_answer") || !strings.Contains(runtime, "job_result_unknown") || strings.Contains(runtime, "intent_set") || strings.Contains(runtime, "id=\"user\"") {
		t.Fatal("unexpected Astra runtime instructions")
	}
}

func TestDeepSeekPromptIsolation(t *testing.T) {
	env := Environment{Model: "gpt-6.3-astra", Communication: true, Jobs: true, Intent: true, Images: true}
	before := env.Instructions("")
	env.DeepSeek = true
	got := env.Instructions("")
	for _, phrase := range []string{"final_answer", "Codex", "commentary"} {
		if strings.Contains(got, phrase) {
			t.Errorf("unexpected %s", phrase)
		}
	}
	for _, phrase := range []string{"Text alone ends", "list_executors", "intent_set", "Read before edit", "send_message"} {
		if !strings.Contains(got, phrase) {
			t.Errorf("missing %s", phrase)
		}
	}
	if !strings.Contains(got, images) {
		t.Error("missing image guidance")
	}
	env.Images = false
	if strings.Contains(env.Instructions(""), images) {
		t.Error("unexpected image guidance for text profile")
	}
	env.Images = true
	env.DeepSeek = false
	if before != env.Instructions("") || !strings.HasPrefix(before, astraBehavior) {
		t.Fatal("Astra prompt changed")
	}
}
