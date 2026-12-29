package workeragent

import (
	"testing"

	sp "github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestUsageProviderReports(t *testing.T) {
	for _, body := range []string{`{"usage":{"prompt_tokens":10,"completion_tokens":3,"prompt_tokens_details":{"cached_tokens":8}}}`, `{"usage":{"input_tokens":10,"output_tokens":3,"input_tokens_details":{"cached_tokens":8}}}`} {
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
