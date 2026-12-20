// Package inference exposes the subset of OpenAI-compatible inference used by zeroloop.
package inference

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/servicehttp"
)

const maxRequest = 16 * 1024 * 1024
const maxResponse = 16 * 1024 * 1024

type Gateway struct {
	base                 *url.URL
	token, upstreamToken string
	models               map[string]bool
	client               *http.Client
}

func New(base, token, upstreamToken string, models []string) (*Gateway, error) {
	u, err := servicehttp.HTTPS(base)
	if err != nil {
		// Plain outbound HTTP is allowed only to a model on the same host.
		local, e := url.Parse(base)
		if e != nil || local.Scheme != "http" || !net.ParseIP(local.Hostname()).IsLoopback() || local.User != nil || local.RawQuery != "" || local.ForceQuery || local.Fragment != "" {
			return nil, fmt.Errorf("inference upstream needs HTTPS or HTTP on numeric loopback")
		}
		u = local
	}
	if token == "" || len(models) == 0 || len(models) > 128 {
		return nil, fmt.Errorf("inference requires a client token and 1–128 allowed models")
	}
	allowed := make(map[string]bool, len(models))
	for _, model := range models {
		if strings.TrimSpace(model) == "" || allowed[model] {
			return nil, fmt.Errorf("empty or duplicate inference model")
		}
		allowed[model] = true
	}
	if upstreamToken != "" && upstreamToken == token {
		return nil, fmt.Errorf("inference service and upstream credentials must be distinct")
	}
	client, err := servicehttp.Client(3*time.Minute, "")
	if err != nil {
		return nil, err
	}
	return &Gateway{base: u, token: token, upstreamToken: upstreamToken, models: allowed, client: client}, nil
}

func (g *Gateway) Handler() http.Handler {
	mux := http.NewServeMux()
	for _, path := range []string{"/chat/completions", "/responses"} {
		mux.HandleFunc("POST /v1"+path, func(w http.ResponseWriter, r *http.Request) { g.forward(w, r, path) })
	}
	return mux
}

func (g *Gateway) forward(w http.ResponseWriter, r *http.Request, path string) {
	if !servicehttp.Authorized(r, g.token) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequest))
	if err != nil {
		http.Error(w, "inference body limit exceeded", http.StatusRequestEntityTooLarge)
		return
	}
	// Check and forward the same canonical fields, preserving provider-specific
	// input and output options without granting access to other endpoints.
	var fields map[string]json.RawMessage
	if r.URL.RawQuery != "" || r.URL.ForceQuery || json.Unmarshal(raw, &fields) != nil ||
		!canonicalKeys(fields, "model", "stream", "background", "tools") {
		http.Error(w, "invalid inference request", http.StatusBadRequest)
		return
	}
	var model string
	if json.Unmarshal(fields["model"], &model) != nil || !g.models[model] {
		http.Error(w, "unsupported inference model", http.StatusBadRequest)
		return
	}
	for _, key := range []string{"stream", "background"} {
		var enabled bool
		if value, ok := fields[key]; ok && (json.Unmarshal(value, &enabled) != nil || enabled) {
			http.Error(w, "only synchronous, non-streaming inference is supported", http.StatusBadRequest)
			return
		}
	}
	if rawTools, ok := fields["tools"]; ok {
		var tools []map[string]json.RawMessage
		if json.Unmarshal(rawTools, &tools) != nil {
			http.Error(w, "invalid inference tools", http.StatusBadRequest)
			return
		}
		for _, tool := range tools {
			var kind string
			if !canonicalKeys(tool, "type") || json.Unmarshal(tool["type"], &kind) != nil || kind != "function" {
				http.Error(w, "only function tools are allowed", http.StatusBadRequest)
				return
			}
		}
		fields["tools"], _ = json.Marshal(tools)
	}
	body, err := json.Marshal(fields)
	if err != nil {
		http.Error(w, "invalid inference body", http.StatusBadRequest)
		return
	}
	upstream := *g.base
	upstream.Path = strings.TrimRight(upstream.Path, "/") + path
	upstream.RawPath = ""
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, upstream.String(), bytes.NewReader(body))
	if err != nil {
		http.Error(w, "inference upstream configuration is invalid", http.StatusBadGateway)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if g.upstreamToken != "" {
		req.Header.Set("Authorization", "Bearer "+g.upstreamToken)
	}
	res, err := g.client.Do(req)
	if err != nil {
		http.Error(w, "inference upstream unavailable", http.StatusBadGateway)
		return
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		// Do not relay upstream error bodies, URLs, headers or credentials.
		if res.StatusCode == http.StatusTooManyRequests {
			http.Error(w, "inference upstream throttled", res.StatusCode)
			return
		}
		http.Error(w, fmt.Sprintf("inference upstream returned HTTP %d", res.StatusCode), http.StatusBadGateway)
		return
	}
	out, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil || len(out) > maxResponse || !json.Valid(out) {
		http.Error(w, "invalid or oversized inference response", http.StatusBadGateway)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(out)
}

func canonicalKeys(fields map[string]json.RawMessage, keys ...string) bool {
	for name := range fields {
		for _, key := range keys {
			if strings.EqualFold(name, key) && name != key {
				return false
			}
		}
	}
	return true
}
