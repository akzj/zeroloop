package storeprotocol

import "github.com/akzj/zeroloop/internal/centerpolicy"

const (
	AstraModel         = "gpt-6.3-astra"
	DeepSeekFlashModel = "deepseek-v4.1-flash"
)

func SupportedModel(name string) bool { return name == AstraModel || IsDeepSeekModel(name) }

func IsDeepSeekModel(name string) bool {
	return name == DeepSeekFlashModel || name == "deepseek-flash" || name == "deepseek-v4-pro"
}

type ModelSettings struct {
	DeepSeek      *DeepSeekOptions `json:"deepseek,omitempty"`
	Effort        string           `json:"reasoning_effort,omitempty"`
	ContextWindow int64            `json:"context_window,omitempty"`
	AutoCompact   int64            `json:"auto_compact_limit,omitempty"`
}

// LLMProfile is the only profile representation returned by the web API.
type LLMProfile struct {
	ModelSettings
	ID      string `json:"id,omitempty"`
	Model   string `json:"model"`
	Preset  string `json:"preset,omitempty"`
	BaseURL string `json:"base_url,omitempty"`
	WireAPI string `json:"wire_api,omitempty"`
}
type StoredProfile struct {
	LLMProfile
	Sealed []byte `json:"sealed,omitempty"`
}
type AgentEdit struct {
	ChildProfile   *string
	ShareExecutors bool
	Name           string
	PreviousName   string
	BindingVersion uint64
	Target         LLMProfile
}
type ProfileQuery struct {
	Delete string
	Edit   *AgentEdit
	Owner  centerpolicy.Subject
	Save   *StoredProfile
	Worker string
	Ref    ChatRef
}
type ProfileResult struct {
	CanMessageParent bool         `json:"can_message_parent,omitempty"`
	Agent            *Agent       `json:"agent,omitempty"`
	InUse            *ChatRef     `json:"in_use,omitempty"`
	BindingVersion   uint64       `json:"binding_version,omitempty"`
	Profiles         []LLMProfile `json:"profiles"`
	// Only resolution by the assigned Worker returns the selected record.
	Selected *StoredProfile       `json:"selected,omitempty"`
	Owner    centerpolicy.Subject `json:"owner"`
}

// ModelBinding travels only over the authenticated Center to Worker interface.
type ModelBinding struct {
	SkillRelease     string `json:"skill_release,omitempty"`
	CanMessageParent bool   `json:"can_message_parent,omitempty"`
	SystemSkill      string `json:"system_skill,omitempty"`
	CanDelegate      bool   `json:"can_delegate,omitempty"`
	BindingVersion   uint64 `json:"binding_version,omitempty"`
	ModelSettings
	Preset  string `json:"preset,omitempty"`
	WireAPI string `json:"wire_api,omitempty"`
	Legacy  bool   `json:"legacy,omitempty"`
	Model   string `json:"model,omitempty"`
	BaseURL string `json:"base_url,omitempty"`
	APIKey  string `json:"api_key,omitempty"`
}
