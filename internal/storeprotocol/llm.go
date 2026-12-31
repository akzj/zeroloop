package storeprotocol

import "github.com/akzj/zeroloop/internal/centerpolicy"

const (
	AstraModel         = "gpt-6.3-astra"
	DeepSeekFlashModel = "deepseek-v4.1-flash"
)

func SupportedModel(name string) bool { return name == AstraModel || name == DeepSeekFlashModel }

// LLMProfile is the only profile representation returned by the web API.
type LLMProfile struct {
	ID    string `json:"id"`
	Model string `json:"model"`
}
type StoredProfile struct {
	LLMProfile
	Sealed []byte `json:"sealed,omitempty"`
}
type ProfileQuery struct {
	Owner  centerpolicy.Subject
	Save   *StoredProfile
	Worker string
	Ref    ChatRef
}
type ProfileResult struct {
	Profiles []LLMProfile `json:"profiles"`
	// Only resolution by the assigned Worker returns the selected record.
	Selected *StoredProfile       `json:"selected,omitempty"`
	Owner    centerpolicy.Subject `json:"owner"`
}

// ModelBinding travels only over the authenticated Center to Worker interface.
type ModelBinding struct {
	Legacy  bool   `json:"legacy,omitempty"`
	Model   string `json:"model,omitempty"`
	BaseURL string `json:"base_url,omitempty"`
	APIKey  string `json:"api_key,omitempty"`
}
