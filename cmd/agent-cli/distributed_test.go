package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akzj/zeroloop/cmd/agent-cli/internal/agentcli"
	"github.com/akzj/zeroloop/cmd/agent-cli/internal/apphost"
	"github.com/akzj/zeroloop/internal/inference"
	"github.com/akzj/zeroloop/internal/remoteexec"
	"github.com/akzj/zeroloop/internal/workerhub"
)

func TestThreeRoleCLIThroughInferenceAndOutboundWorker(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("Unix worker fixture")
	}
	const inferenceToken = "fixture-middle-inference-token-not-a-secret"
	const workerToken = "fixture-worker-west-token-not-a-secret"
	const upstreamKey = "fixture-private-model-key"
	t.Setenv("ZEROLOOP_INFERENCE_TOKEN", inferenceToken)
	t.Setenv("FIXTURE_WORKER_TOKEN", workerToken)
	dir := t.TempDir()
	write := func(name string, data []byte) string {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	cfg := write("config.yaml", []byte(`default_llm: private
llms:
  - id: private
    provider: chat
    model: local-fixture
    base_url: https://never-use-this-route.invalid/v1
    api_key_env: FIXTURE_UNSET_PROVIDER_KEY
`))
	hubCfg := write("hub.json", []byte(`{"workers":{"west":{"token_env":"FIXTURE_WORKER_TOKEN","tasks":["status"]}}}`))
	var calls atomic.Int32
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || r.URL.Path != "/internal/chat/completions" || r.Header.Get("Authorization") != "Bearer "+upstreamKey {
			t.Error("incorrect model endpoint or credential")
			http.Error(w, "fixture", http.StatusBadRequest)
			return
		}
		var req struct {
			Model string          `json:"model"`
			Msgs  json.RawMessage `json:"messages"`
			Tools json.RawMessage `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Model != "local-fixture" ||
			!bytes.Contains(req.Tools, []byte(`"enum":["west.status"]`)) || bytes.Contains(req.Tools, []byte(`"name":"run_bash"`)) {
			t.Errorf("bad inference request: %v", err)
			http.Error(w, "fixture", http.StatusBadRequest)
			return
		}
		step := calls.Add(1)
		var name, args string
		switch step {
		case 1:
			if !bytes.Contains(req.Msgs, []byte("Check west node")) {
				t.Error("user input did not reach model")
			}
			name, args = "send_to", `{"to":"user","text":"checking west"}`
		case 2:
			name, args = "run_task", `{"task":"west.status"}`
		case 3:
			var messages []struct {
				CallID  string `json:"tool_call_id"`
				Content string `json:"content"`
			}
			var result agentcli.BashCompleted
			if err := json.Unmarshal(req.Msgs, &messages); err != nil {
				t.Error(err)
			}
			for _, message := range messages {
				if message.CallID == "call_2" {
					if err := json.Unmarshal([]byte(message.Content), &result); err != nil {
						t.Error(err)
					}
				}
			}
			if result.Tool != "run_task" || result.JobID == "" || !result.Sync || result.Error != "" || result.Stdout != "worker-out:unset" || result.Stderr != "worker-stderr" || result.ExitCode == nil || *result.ExitCode != 7 {
				t.Errorf("worker result missing from subsequent inference: %+v", result)
			}
			name, args = "send_to", `{"to":"user","text":"West returned exit 7 with worker output."}`
		case 4:
			name, args = "wait", `{}`
		default:
			t.Errorf("unexpected inference call %d", step)
			http.Error(w, "fixture", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"id": fmt.Sprint("fixture_", step), "choices": []any{map[string]any{
			"finish_reason": "tool_calls", "message": map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{
				"id": fmt.Sprint("call_", step), "type": "function", "function": map[string]string{"name": name, "arguments": args},
			}}},
		}}})
	}))
	defer backend.Close()
	gateway, err := inference.New(backend.URL+"/internal", inferenceToken, upstreamKey, []string{"local-fixture"})
	if err != nil {
		t.Fatal(err)
	}
	private := httptest.NewTLSServer(gateway.Handler())
	defer private.Close()
	cert := write("test-cert.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: private.Certificate().Raw}))
	keyBytes, err := x509.MarshalPKCS8PrivateKey(private.TLS.Certificates[0].PrivateKey)
	if err != nil {
		t.Fatal(err)
	}
	key := write("test-key.pem", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyBytes}))

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	workerDone := make(chan error, 1)
	go func() {
		workerDone <- workerhub.Connect(ctx, "https://"+addr, "west", "FIXTURE_WORKER_TOKEN", cert,
			remoteexec.Registry{Tasks: map[string]remoteexec.Task{"status": {
				Argv: []string{"/bin/sh", "-c", `printf 'worker-out:%s' "${FIXTURE_WORKER_TOKEN:-unset}"; printf 'worker-stderr' >&2; exit 7`},
				Dir:  dir, TimeoutSeconds: 3,
			}}}, io.Discard)
	}()
	defer func() {
		cancel()
		if err := <-workerDone; !errors.Is(err, context.Canceled) {
			t.Errorf("worker stopped unexpectedly: %v", err)
		}
	}()
	var out, log bytes.Buffer
	args := []string{"cli", "-dir", dir, "-config", cfg, "-prompt", "Check west node", "-bash-timeout", "10s", "-bash-sync-wait", "8s",
		"-worker-hub-config", hubCfg, "-worker-hub-addr", addr, "-worker-hub-tls-cert", cert, "-worker-hub-tls-key", key,
		"-inference-url", private.URL + "/v1", "-inference-ca", cert}
	if err := run(ctx, args, strings.NewReader(""), &out, &log, false, apphost.DefaultClients()); err != nil {
		t.Fatalf("middle service: %v; log: %s", err, &log)
	}
	if calls.Load() != 4 || !strings.Contains(out.String(), "West returned exit 7 with worker output.") {
		t.Fatalf("end-to-end reply missing: calls=%d, stdout=%q, log=%q", calls.Load(), &out, &log)
	}
}
