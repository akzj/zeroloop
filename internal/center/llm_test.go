package center

import (
	"encoding/json"
	"testing"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/llmcatalog"
	sp "github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestProfileAADKeepsCatalogCompatibility(t *testing.T) {
	v := &profileVault{catalog: llmcatalog.Catalog{sp.AstraModel: {Model: sp.AstraModel, BaseURL: "https://gpt.example/v1"}}}
	owner := centerpolicy.Subject{Issuer: "https://issuer.example", ID: "user-1"}
	legacy := sp.LLMProfile{ID: "personal", Model: sp.AstraModel}
	want, _ := json.Marshal([]string{"zeroloop-llm-v1", owner.Issuer, owner.ID, legacy.ID, legacy.Model, "https://gpt.example/v1"})
	if got := string(v.aad(owner, legacy)); got != string(want) {
		t.Fatalf("legacy catalog AAD changed: %s != %s", got, want)
	}
	custom := sp.LLMProfile{ID: "proxy", Model: "org/alias", BaseURL: "https://gpt.example/v1", WireAPI: "responses"}
	messages := custom
	messages.WireAPI = "messages"
	if string(v.aad(owner, custom)) == string(v.aad(owner, messages)) {
		t.Fatal("wire format not bound into AAD")
	}
	settings := custom
	settings.ModelSettings = sp.ModelSettings{Effort: "high", ContextWindow: 64000, AutoCompact: 48000}
	if string(v.aad(owner, settings)) == string(v.aad(owner, custom)) {
		t.Fatal("model settings not bound into AAD")
	}
	mismatch := custom
	mismatch.Preset = sp.DeepSeekFlashModel
	if v.endpoint(mismatch) != "" {
		t.Fatal("mismatched preset accepted")
	}
}
