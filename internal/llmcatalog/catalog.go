// Package llmcatalog defines operator-approved destinations. Users cannot set
// endpoints, wire protocols, local paths or credential environment variables.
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
	CAFile        string `json:"ca_file,omitempty"`
	Model         string `json:"model"`
	BaseURL       string `json:"base_url"`
	ContextWindow int64  `json:"context_window"`
	AutoCompact   int64  `json:"auto_compact_limit"`
	Effort        string `json:"reasoning_effort"`
}
type Catalog map[string]Entry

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
		if !slices.Contains(allowed, e.Effort) {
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
