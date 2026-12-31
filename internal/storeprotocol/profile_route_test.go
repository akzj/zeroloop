package storeprotocol

import "testing"

func TestProfileRoute(t *testing.T) {
	p := LLMProfile{Model: "org/alias-v2:fast", WireAPI: "responses"}
	for _, base := range []string{"http://example.com", "https://localhost:8080", "https://[::1]/api", "https://user@example.com", "https://example.com?token=x", "https://example.com/#secret", "https://example.com:99999"} {
		p.BaseURL = base
		if p.ValidRoute() {
			t.Errorf("accepted %q", base)
		}
	}
	p.BaseURL = "https://10.1.0.1/v1"
	if !p.ValidRoute() {
		t.Fatal("private HTTPS endpoint should be evaluated by Worker")
	}
	p.BaseURL = "https://api.example.com:8443/proxy/v1"
	if !p.ValidRoute() {
		t.Fatal("rejected valid base")
	}
	p.Model = "bad\nmodel"
	if p.ValidRoute() {
		t.Fatal("accepted control character")
	}
}
