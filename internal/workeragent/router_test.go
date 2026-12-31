package workeragent

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"github.com/akzj/zeroloop/pkg/engine/history"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/llmcatalog"
	sp "github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/internal/workeragent/jsonstore"
	"github.com/akzj/zeroloop/protocol"
)

func TestProfileRouting(t *testing.T) {
	ctx := t.Context()
	provider := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in struct{ Model string }
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			t.Error("bad model payload")
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/responses":
			if in.Model != sp.AstraModel || r.Header.Get("Authorization") != "Bearer gpt-fixture" || r.Header.Get("x-api-key") != "" {
				t.Error("wrong GPT binding")
			}
			fmt.Fprint(w, `{"id":"resp","object":"response","status":"completed","output":[{"type":"message","role":"assistant","id":"m","phase":"final_answer","content":[{"type":"output_text","text":"done"}]}],"usage":{"input_tokens":12,"output_tokens":3,"total_tokens":15,"input_tokens_details":{"cached_tokens":8}}}`)
		case "/messages":
			if in.Model != sp.DeepSeekFlashModel || r.Header.Get("x-api-key") != "ds-fixture" || r.Header.Get("Authorization") != "" {
				t.Error("wrong DeepSeek binding")
			}
			fmt.Fprint(w, `{"id":"m","type":"message","role":"assistant","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn","usage":{"input_tokens":4,"cache_read_input_tokens":8,"output_tokens":3}}`)
		default:
			t.Error("unexpected model route")
		}
	}))
	defer provider.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: provider.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	expected := map[string]string{"one": sp.AstraModel, "two": sp.DeepSeekFlashModel}
	reported := make(chan sp.UsageRecord, 20)
	center := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/llm-binding":
			var ref sp.ChatRef
			json.NewDecoder(r.Body).Decode(&ref)
			b := sp.ModelBinding{Model: expected[ref.WorkspaceID], BaseURL: provider.URL, APIKey: "gpt-fixture"}
			if ref.WorkspaceID == "two" {
				b.APIKey = "ds-fixture"
			}
			if ref.WorkspaceID == "wrong" {
				b.Model = sp.AstraModel
				b.BaseURL = "https://wrong.example"
			}
			json.NewEncoder(w).Encode(b)
		case "/v1/usage":
			var record sp.UsageRecord
			if json.NewDecoder(r.Body).Decode(&record) != nil {
				t.Error("usage decode")
			}
			reported <- record
		case "/v1/budget":
			fmt.Fprint(w, `{}`)
		default:
			t.Error("unexpected Center request")
		}
	}))
	defer center.Close()
	st, err := jsonstore.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	meter := &usageMeter{store: st, origin: center.URL, client: center.Client(), inflight: map[string]bool{}}
	catalog := llmcatalog.Catalog{}
	for _, m := range expected {
		catalog[m] = llmcatalog.Entry{Model: m, BaseURL: provider.URL, CAFile: ca, ContextWindow: 512000, AutoCompact: 64000}
	}
	model, update, closeModel, err := sessionModel(Config{RouteProfiles: true, Catalog: catalog, meter: meter})
	if err != nil {
		t.Fatal(err)
	}
	defer closeModel()
	var wg sync.WaitGroup
	for ws, want := range expected {
		wg.Go(func() {
			in := compactFixture()
			in.Agent.WorkspaceID = protocol.WorkspaceID(ws)
			out, err := model.Generate(withAttempt(ctx, in.Agent, "inference", 1), in)
			if err != nil || out.Usage == nil || out.Usage.Model != want || out.Usage.TotalTokens != 15 {
				t.Errorf("%s usage=%v error=%v", ws, out.Usage, err)
			}
		})
	}
	wg.Wait()
	for _, ws := range []string{"wrong", "missing"} {
		in := compactFixture()
		in.Agent.WorkspaceID = protocol.WorkspaceID(ws)
		if _, err := model.Generate(ctx, in); err == nil {
			t.Fatal("unexpected fallback")
		}
	}
	files, err := st.UsageFiles()
	if err != nil || len(files) != 2 {
		t.Fatal(len(files), err)
	}
	for _, path := range files {
		var r sp.UsageRecord
		if err = st.PendingUsage(ctx, path, &r); err != nil || r.Model != expected[r.WorkspaceID] || r.Input != 12 || r.Output != 3 || r.Cached == nil || *r.Cached != 8 {
			t.Fatal(r, err)
		}
	}
	for ws := range expected {
		in := compactFixture()
		in.Agent.WorkspaceID = protocol.WorkspaceID(ws)
		in.LastModelInputThrough = 2
		in.History = branchEntries{{Seq: 1, Message: protocol.Message{Kind: protocol.UserMessage, Payload: []byte(strings.Repeat("old", 40000))}}, {Seq: 2, Message: protocol.Message{Kind: protocol.AssistantMessage, Payload: []byte(`"reply"`)}}, {Seq: 3, Message: protocol.Message{Kind: protocol.UserMessage, Payload: []byte(`"new"`)}}}
		checked, applied := false, false
		in.BranchCheck = func(err error) {
			checked = true
			if err != nil {
				t.Error(ws, err)
			}
		}
		update(ctx, in, &modelcontext.Usage{}, func(summary string, remove []history.Seq) error {
			applied = summary == "done" && len(remove) == 1 && remove[0] == 1
			return nil
		})
		if !checked || !applied {
			t.Fatal(ws, "branch preflight skipped")
		}
	}
	if !meter.flush(ctx, "") {
		t.Fatal("usage flush")
	}
	parts := map[string]int{}
	for len(reported) > 0 {
		r := <-reported
		if r.Purpose == "selection" && r.Model == expected[r.WorkspaceID] {
			parts[r.WorkspaceID]++
		}
	}
	if parts["one"] != 3 || parts["two"] != 3 {
		t.Fatal("branch metering", parts)
	}

}

func TestManualModelRoutes(t *testing.T) {
	const alias = "org/custom:v2"
	r := modelRouter{catalog: llmcatalog.Catalog{sp.AstraModel: {Model: sp.AstraModel, BaseURL: "https://catalog.example/v1"}}}
	cfg, err := r.customConfig(sp.ModelBinding{Model: alias, Preset: sp.AstraModel, BaseURL: "https://catalog.example/v1"})
	if err != nil || cfg.Model != alias || cfg.Provider != "responses" || cfg.checkEndpoint {
		t.Fatal("server alias was not routed")
	}
	filled := sp.ModelBinding{Model: alias, Preset: sp.AstraModel, BaseURL: "https://catalog.example/v1", WireAPI: "responses", ModelSettings: sp.ModelSettings{Effort: "high", ContextWindow: 64000, AutoCompact: 48000}}
	cfg, err = r.customConfig(filled)
	if err != nil || cfg.AutoCompactLimit != 48000 || cfg.ContextWindow != 64000 || cfg.ReasoningEffort != "high" || !cfg.checkEndpoint {
		t.Fatal("template overrides lost", err)
	}
	filled.BaseURL = "https://another.example/v1"
	if _, err := r.customConfig(filled); err == nil {
		t.Fatal("untrusted route treated as preset")
	}
	for _, wire := range []string{"chat", "responses", "messages"} {
		t.Run(wire, func(t *testing.T) {
			b := sp.ModelBinding{Model: alias, BaseURL: "https://proxy.example/prefix/v1", WireAPI: wire, APIKey: "fixture", ModelSettings: sp.ModelSettings{Effort: "low"}}
			if wire == "messages" {
				off, zero := false, 0.0
				b.DeepSeek = &sp.DeepSeekOptions{MaxTokens: 12345, Temperature: &zero, StopSequences: []string{"done"}, HarnessHeaders: &off}
			}
			c, err := r.customConfig(b)
			if err != nil || !c.checkEndpoint || c.APIKeyEnv != "" || c.CAFile != "" || c.Model != alias || c.BaseURL != b.BaseURL {
				t.Fatal("incorrect custom config", err)
			}
			// Exercise the actual SDK against an isolated local TLS fixture.
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				var in struct {
					MaxTokens   int64 `json:"max_tokens"`
					Temperature *float64
					Stop        []string `json:"stop_sequences"`
					Model       string
					Reasoning   struct{ Effort string }
					Effort      string                  `json:"reasoning_effort"`
					Output      struct{ Effort string } `json:"output_config"`
				}
				if json.NewDecoder(req.Body).Decode(&in) != nil || in.Model != alias {
					t.Error("model alias changed")
				}
				if map[string]string{"chat": in.Effort, "responses": in.Reasoning.Effort, "messages": in.Output.Effort}[wire] != "low" {
					t.Error("reasoning effort missing")
				}
				w.Header().Set("Content-Type", "application/json")
				if wire == "messages" {
					if in.MaxTokens != 12345 || in.Temperature == nil || *in.Temperature != 0 || len(in.Stop) != 1 || in.Stop[0] != "done" || req.Header.Get("x-deepseek-harness-session-id") != "" {
						t.Error("DeepSeek options lost")
					}
					if req.Header.Get("x-api-key") != "fixture" || req.Header.Get("Authorization") != "" {
						t.Error("incorrect messages headers")
					}
				} else if req.Header.Get("Authorization") != "Bearer fixture" || req.Header.Get("x-api-key") != "" {
					t.Error("incorrect OpenAI headers")
				}
				switch req.URL.Path {
				case "/prefix/v1/chat/completions":
					fmt.Fprint(w, `{"id":"c","choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"ok"}}]}`)
				case "/prefix/v1/messages":
					fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn"}`)
				case "/prefix/v1/responses":
					fmt.Fprint(w, `{"id":"r","status":"completed","output":[{"type":"message","role":"assistant","content":[{"type":"output_text","text":"ok"}]}]}`)
				default:
					t.Error(req.URL.Path)
				}
			}))
			defer srv.Close()
			c.BaseURL = srv.URL + "/prefix/v1"
			b.BaseURL = c.BaseURL
			c.CAFile = filepath.Join(t.TempDir(), "ca.pem")
			if err := os.WriteFile(c.CAFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}), 0600); err != nil {
				t.Fatal(err)
			}
			// Exercise the real transport and SDK wrappers. A policy denial
			// must survive wrapping without entering short or long retries.
			blocked, _, closeBlocked, err := directModel(c)
			if err != nil {
				t.Fatal(err)
			}
			_, err = (&guardedModel{Model: blocked}).Generate(context.WithValue(t.Context(), tenantKey{}, b), compactFixture())
			closeBlocked()
			var failure runFailure
			var transient transientFailure
			if !errors.As(err, &failure) || failure.code != centerprotocol.FailureModelNetwork || errors.As(err, &transient) {
				t.Fatalf("unexpected policy failure %v: %s", err, failure.code)
			}
			c.checkEndpoint = false
			m, _, closeModel, err := directModel(c)
			if err != nil {
				t.Fatal(err)
			}
			defer closeModel()
			out, err := m.Generate(context.WithValue(t.Context(), tenantKey{}, b), compactFixture())
			if err != nil || !out.EndsTurn() {
				t.Fatal("custom generation failed", err)
			}
		})
	}
}
func TestPublicModelAddresses(t *testing.T) {
	publicModelDialer := ModelNetworkPolicy{}.dialer("https://example.com")
	for _, addr := range []string{"127.0.0.1:443", "10.0.0.1:443", "169.254.169.254:443", "[::1]:443", "[::ffff:192.168.0.1]:443", "[fd00::1]:443", "100.64.0.1:443"} {
		if publicModelDialer.Control("tcp", addr, nil) == nil {
			t.Errorf("accepted %s", addr)
		}
	}
	if publicModelDialer.Control("tcp", "8.8.8.8:443", nil) != nil {
		t.Error("public address rejected")
	}
}

func TestModelNetworkPolicy(t *testing.T) {
	const base = "https://proxy.example/v1"
	prod, err := NewModelNetworkPolicy(false, "https://other.example, "+base+"/")
	if err != nil {
		t.Fatal(err)
	}
	dev, _ := NewModelNetworkPolicy(true, "")
	for _, bad := range []string{"http://proxy.example", "https://user@proxy.example", base + ",", base + "?q=1"} {
		if _, err := NewModelNetworkPolicy(false, bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	for _, tc := range []struct {
		policy  ModelNetworkPolicy
		url     string
		allowed bool
	}{
		{prod, base, true}, {prod, base + "2", false}, {prod, base + "/sub", false}, {prod, "https://proxy.example:8443/v1", false},
		{dev, base, true}, {ModelNetworkPolicy{}, base, false},
	} {
		for _, wire := range []string{"responses", "messages", "chat"} {
			r := modelRouter{config: Config{ModelNetwork: tc.policy}, catalog: llmcatalog.Catalog{sp.AstraModel: {Model: sp.AstraModel, BaseURL: base}}}
			c, err := r.customConfig(sp.ModelBinding{BaseURL: tc.url, WireAPI: wire, Model: "custom"})
			if err != nil || !c.checkEndpoint {
				t.Fatal(wire, err)
			}
			check := c.ModelNetwork.dialer(c.BaseURL).Control
			for _, addr := range []string{"10.0.1.4:443", "[fd00::1]:443", "[::ffff:192.168.0.1]:443"} {
				if (check("tcp", addr, nil) == nil) != tc.allowed {
					t.Errorf("%s %s %s", wire, tc.url, addr)
				}
			}
			for _, addr := range []string{"127.0.0.1:443", "169.254.169.254:443", "[::1]:443"} {
				if check("tcp", addr, nil) != errModelNetworkDenied {
					t.Error(addr)
				}
			}
		}
	}
}

func TestCustomAdapterCacheReuseAndBound(t *testing.T) {
	r := &modelRouter{config: Config{}, catalog: llmcatalog.Catalog{sp.AstraModel: {Model: sp.AstraModel, BaseURL: "https://catalog.example/v1"}}}
	binding := sp.ModelBinding{Model: "org/custom:v2", BaseURL: "https://proxy.example/v1", WireAPI: "responses", APIKey: "first"}
	if _, err := r.customAdapter(binding); err != nil {
		t.Fatal(err)
	}
	rotated := binding
	rotated.APIKey = "second"
	if _, err := r.customAdapter(rotated); err != nil {
		t.Fatal(err)
	}
	if len(r.custom) != 1 || len(r.customSeq) != 1 {
		t.Fatalf("custom route cache not reused: %d", len(r.custom))
	}
	for i := 0; i < maxCustomRoutes+4; i++ {
		b := binding
		b.BaseURL = fmt.Sprintf("https://p%d.example/v1", i)
		if _, err := r.customAdapter(b); err != nil {
			t.Fatal(err)
		}
	}
	if len(r.custom) != maxCustomRoutes || len(r.customSeq) != maxCustomRoutes {
		t.Fatalf("cache not bounded: %d", len(r.custom))
	}
	r.close()
	if r.custom != nil || r.customSeq != nil {
		t.Fatal("cache not released")
	}
}

func TestDeepSeekSettingsCache(t *testing.T) {
	b := sp.ModelBinding{Model: "deepseek-flash", WireAPI: "messages", BaseURL: "https://example.com/v1"}
	b.DeepSeek = &sp.DeepSeekOptions{StopSequences: []string{"done"}}
	key := customRoute(b)
	b.DeepSeek = &sp.DeepSeekOptions{StopSequences: []string{"done"}}
	if customRoute(b) != key {
		t.Fatal("equivalent profiles missed cache")
	}
	b.DeepSeek.StopSequences[0] = "other"
	if customRoute(b) == key {
		t.Fatal("different stop sequences shared an adapter")
	}
}

func TestDeepSeekImagesAndLimits(t *testing.T) {
	if !(Config{Model: "deepseek-flash"}).dsImages() || (Config{Model: "deepseek-v4-pro"}).dsImages() {
		t.Fatal("model capabilities")
	}
	on := true
	cfg := Config{Model: "alias", DeepSeek: &sp.DeepSeekOptions{ImageInput: &on, MaxImagesPerRequest: 1, MaxInlineRequestImageBytes: 3}}
	if !cfg.dsImages() {
		t.Fatal("custom image capability ignored")
	}
	b := newDSImageBudget(cfg.DeepSeek)
	payload := []string{"data:image/jpeg;base64,YWJj"}
	blocks, err := b.blocks(payload, "", true)
	if err != nil || len(blocks) != 1 || blocks[0].Source == nil || blocks[0].Source.MediaType != "image/jpeg" {
		t.Fatal("image only request")
	}
	if _, err = b.blocks(payload, "", true); !errors.Is(err, errImage) {
		t.Fatal("accepted oversized request")
	}
	blocks, err = b.blocks(payload, "", false)
	if err != nil || len(blocks) != 1 || blocks[0].Source != nil || blocks[0].Type != "text" {
		t.Fatal("image sent to text profile")
	}
	for _, url := range []string{"https://external.example/image", "data:image/png;base64,!!!!", "data:image/png;base64,YWJjZA=="} {
		b = newDSImageBudget(cfg.DeepSeek)
		data := []string{url}
		if _, err = b.blocks(data, "", true); !errors.Is(err, errImage) {
			t.Fatal("accepted invalid or oversized image")
		}
	}
}
