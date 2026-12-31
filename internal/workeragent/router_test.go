package workeragent

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"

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
		catalog[m] = llmcatalog.Entry{Model: m, BaseURL: provider.URL, CAFile: ca}
	}
	model, _, closeModel, err := sessionModel(Config{RouteProfiles: true, Catalog: catalog, meter: meter})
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
}
