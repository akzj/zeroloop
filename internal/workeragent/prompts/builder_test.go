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
					"first tool call":                   false,
					"closeout":                          false,
					"status update":                     false,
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
