package workeragent

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	sp "github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/internal/workeragent/jsonstore"
	"github.com/akzj/zeroloop/protocol"
)

func TestUsageProviderReports(t *testing.T) {
	for _, body := range []string{`{"usage":{"input_tokens":2,"cache_read_input_tokens":8,"output_tokens":3}}`, `{"usage":{"prompt_tokens":10,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":8}}}`, `{"usage":{"input_tokens":10,"output_tokens":3,"input_tokens_details":{"cached_tokens":8}}}`} {
		r := sp.UsageRecord{Missing: true}
		parseUsage(&r, 429, []byte(body))
		if r.Status != "failed" || r.Total != 13 || r.Missing || r.Cached == nil || *r.Cached != 8 {
			t.Fatal(r)
		}
	}
	r := sp.UsageRecord{Missing: true}
	parseUsage(&r, 200, []byte("{}"))
	if !r.Missing {
		t.Fatal(r)
	}
}

func TestBudgetBlocksProviderAfterRetry(t *testing.T) {
	ctx := t.Context()
	st, err := jsonstore.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var total atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/budget":
			json.NewEncoder(w).Encode(sp.BudgetView{Agent: sp.Budget{DailyTokens: 8}, AgentToday: sp.Totals{Total: total.Load()}})
		case "/v1/usage":
			var v sp.UsageRecord
			if json.NewDecoder(r.Body).Decode(&v) != nil || v.Attempt != 2 || v.Purpose != "selection" {
				t.Error(v)
			}
			total.Add(v.Total)
		default:
			t.Error(r.URL.Path)
		}
	}))
	defer srv.Close()
	m := usageMeter{store: st, origin: srv.URL, client: srv.Client(), model: "mock", inflight: map[string]bool{}}
	a := attemptInfo{ref: protocol.AgentRef{WorkspaceID: "ws", AgentID: "a"}, purpose: "selection", attempt: 2}
	finish, err := m.begin(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	finish(429, []byte(`{"usage":{"total_tokens":8}}`))
	if _, err = m.begin(ctx, a); err == nil || total.Load() != 8 {
		t.Fatal(err, total.Load())
	}
}
