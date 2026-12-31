package llmcatalog

import (
	"os"
	"path/filepath"
	"testing"

	sp "github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestCatalog(t *testing.T) {
	file := filepath.Join(t.TempDir(), "models.json")
	write := func(items string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(`{"models":[`+items+`]}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const gpt = `{"model":"gpt-6.3-astra","base_url":"https://gpt.test/v1/","context_window":100000}`
	const ds = `{"model":"deepseek-v4.1-flash","base_url":"https://ds.test/anthropic","reasoning_effort":"off"}`
	write(gpt + "," + ds)
	got, err := Load(file)
	if err != nil || len(got) != 2 || got[sp.AstraModel].AutoCompact != 90000 || got[sp.AstraModel].BaseURL != "https://gpt.test/v1" {
		t.Fatal(got, err)
	}
	for _, items := range []string{"", gpt + "," + gpt, `{"model":"other","base_url":"https://model.test"}`, `{"model":"deepseek-v4.1-flash","base_url":"http://model.test"}`, `{"model":"gpt-6.3-astra","base_url":"https://model.test","api_key":"not-allowed"}`, `{"model":"deepseek-v4.1-flash","base_url":"https://model.test","reasoning_effort":"xhigh"}`} {
		write(items)
		if _, err := Load(file); err == nil {
			t.Fatalf("unexpected acceptance: %s", items)
		}
	}
}
