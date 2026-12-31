// Package llmcatalog defines administrator-managed model presets.
// Personal proxy routes are validated independently of these trusted presets.
package llmcatalog

import (
	"errors"
	"os"
	"slices"
	"strings"

	"github.com/akzj/zeroloop/internal/servicehttp"
	sp "github.com/akzj/zeroloop/internal/storeprotocol"
)

type Entry struct {
	DeepSeek      *sp.DeepSeekOptions `json:"deepseek,omitempty"`
	CAFile        string              `json:"ca_file,omitempty"`
	Model         string              `json:"model"`
	BaseURL       string              `json:"base_url"`
	ContextWindow int64               `json:"context_window"`
	AutoCompact   int64               `json:"auto_compact_limit"`
	Effort        string              `json:"reasoning_effort"`
}
type Catalog map[string]Entry

func (e Entry) WireAPI() string {
	if sp.IsDeepSeekModel(e.Model) {
		return "messages"
	}
	return "responses"
}

// Template contains only fields that users can copy into a profile.
func (e Entry) Template() sp.LLMProfile {
	return sp.LLMProfile{Model: e.Model, BaseURL: e.BaseURL, WireAPI: e.WireAPI(), ModelSettings: sp.ModelSettings{
		DeepSeek: e.DeepSeek, Effort: e.Effort, ContextWindow: e.ContextWindow, AutoCompact: e.AutoCompact}}
}

func (c Catalog) MatchesPreset(id, base, api string) bool {
	e, ok := c[id]
	return ok && e.Model == id && e.BaseURL == base && e.WireAPI() == api
}

// Match returns the lexicographically first matching preset so callers never
// depend on map iteration order when catalog entries share an endpoint.
func (c Catalog) Match(base, api string) string {
	matched := ""
	for id, e := range c {
		if e.BaseURL == base && e.WireAPI() == api && (matched == "" || id < matched) {
			matched = id
		}
	}
	return matched
}

func Load(path string) (Catalog, error) {
	if path == "" {
		return nil, nil
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var fields struct {
		Models []Entry `json:"models"`
	}
	bad := errors.New("invalid LLM catalog")
	if servicehttp.Decode(f, 16384, &fields) != nil || len(fields.Models) == 0 {
		return nil, bad
	}
	out := Catalog{}
	for _, e := range fields.Models {
		u, err := servicehttp.HTTPS(e.BaseURL)
		if err != nil || u.RawPath != "" || !sp.SupportedModel(e.Model) || out[e.Model].Model != "" || e.ContextWindow < 0 || e.AutoCompact < 0 || e.ContextWindow > 0 && e.AutoCompact >= e.ContextWindow {
			return nil, bad
		}
		allowed := []string{"", "low", "high"}
		if e.Model == sp.AstraModel {
			allowed = append(allowed, "medium", "xhigh")
		} else {
			allowed = append(allowed, "off", "max")
		}
		if !e.DeepSeek.ValidFor(e.WireAPI()) || !slices.Contains(allowed, e.Effort) {
			return nil, bad
		}
		e.BaseURL = strings.TrimRight(e.BaseURL, "/")
		if e.AutoCompact == 0 {
			e.AutoCompact = e.ContextWindow - e.ContextWindow/10
		}
		out[e.Model] = e
	}
	return out, nil
}
