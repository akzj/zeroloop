package apphost

import "testing"

func TestValidateAgentIDAllowsHyphenatedNames(t *testing.T) {
	for _, id := range []string{"glm-dev", "bash", "a", "Agent_1"} {
		if err := ValidateAgentID(id); err != nil {
			t.Fatalf("%q should be valid: %v", id, err)
		}
	}
	for _, id := range []string{"", "1glm", "glm.dev", "glm–dev", "-glm"} {
		if err := ValidateAgentID(id); err == nil {
			t.Fatalf("%q should be rejected", id)
		}
	}
}
