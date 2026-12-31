package workeragent

import "errors"

const DeepSeekProfile = "deepseek"

// An omitted profile preserves legacy wire and model-specific prompt selection.
func (c Config) ValidateProfile() error {
	if !c.DeepSeek.ValidFor(c.Provider) || c.DeepSeek != nil && c.Profile != DeepSeekProfile {
		return errors.New("invalid DeepSeek Messages settings")
	}
	switch c.Profile {
	case "":
		return nil
	case "codex":
		if c.Provider != "responses" {
			return errors.New("codex requires wire_api responses")
		}
	case DeepSeekProfile:
		if c.Provider != "messages" || c.PromptCacheBreakpoints {
			return errors.New("deepseek requires messages and no Responses cache breakpoints")
		}
		switch c.ReasoningEffort {
		case "", "off", "low", "high", "max":
		default:
			return errors.New("deepseek reasoning effort must be off, low, high or max")
		}
	default:
		return errors.New("unknown model_profile")
	}
	return nil
}
