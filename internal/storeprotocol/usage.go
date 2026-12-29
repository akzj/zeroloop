package storeprotocol

import (
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
)

var UsageZone = time.FixedZone("Asia/Shanghai", 8*3600)

func UsageDay(t time.Time) string { return t.In(UsageZone).Format(time.DateOnly) }

type UsageRecord struct {
	ChatRef
	ID        string    `json:"request_id"`
	Model     string    `json:"model"`
	Purpose   string    `json:"purpose"`
	Created   time.Time `json:"created_at"`
	Attempt   int       `json:"attempt"`
	Duration  int64     `json:"duration_ms"`
	Status    string    `json:"status"`
	Input     int64     `json:"input_tokens"`
	Output    int64     `json:"output_tokens"`
	Total     int64     `json:"total_tokens"`
	Cached    *int64    `json:"cached_tokens,omitempty"`
	Reasoning *int64    `json:"reasoning_tokens,omitempty"`
	Missing   bool      `json:"missing"`
}
type UsageQuery struct {
	ChatRef
	Owner    centerpolicy.Subject
	Worker   string
	Record   *UsageRecord
	From, To string
}
type Totals struct {
	Input            int64 `json:"input_tokens"`
	Output           int64 `json:"output_tokens"`
	Total            int64 `json:"total_tokens"`
	Cached           int64 `json:"cached_tokens"`
	Reasoning        int64 `json:"reasoning_tokens"`
	Calls            int64 `json:"calls"`
	Retries          int64 `json:"retries"`
	Missing          int64 `json:"missing"`
	MissingCache     int64 `json:"missing_cache"`
	MissingReasoning int64 `json:"missing_reasoning"`
	Compactions      int64 `json:"compaction_calls"`
	Failed           int64 `json:"failed"`
}

func (t *Totals) Add(v Totals) {
	t.Input += v.Input
	t.Output += v.Output
	t.Total += v.Total
	t.Cached += v.Cached
	t.Reasoning += v.Reasoning
	t.Calls += v.Calls
	t.Retries += v.Retries
	t.Missing += v.Missing
	t.MissingCache += v.MissingCache
	t.MissingReasoning += v.MissingReasoning
	t.Compactions += v.Compactions
	t.Failed += v.Failed
}
func (r UsageRecord) Totals() Totals {
	t := Totals{Input: r.Input, Output: r.Output, Total: r.Total, Calls: 1}
	if r.Cached != nil {
		t.Cached = *r.Cached
	} else {
		t.MissingCache++
	}
	if r.Reasoning != nil {
		t.Reasoning = *r.Reasoning
	} else {
		t.MissingReasoning++
	}
	if r.Missing {
		t.Missing++
	}
	if r.Attempt > 1 {
		t.Retries++
	}
	if r.Purpose != "inference" {
		t.Compactions++
	}
	if r.Status != "completed" {
		t.Failed++
	}
	return t
}

type UsageReport struct {
	Totals
	Today    Totals            `json:"today"`
	Lifetime Totals            `json:"lifetime"`
	Days     map[string]Totals `json:"days,omitempty"`
	Agents   map[string]Totals `json:"agents,omitempty"`
	Models   map[string]Totals `json:"models,omitempty"`
	Purposes map[string]Totals `json:"purposes,omitempty"`
}
