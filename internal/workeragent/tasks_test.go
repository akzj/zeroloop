package workeragent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centertask"
	"github.com/akzj/zeroloop/internal/keyservice"
	"github.com/akzj/zeroloop/pkg/engine"
)

func TestSessionRunRegisteredTaskReturnsJobID(t *testing.T) {
	testSessionJob(t, centerprotocol.ToolRunRegisteredTask, centerpolicy.OperationTask, "uptime")
}

func TestSessionSubmitsLargeShellScript(t *testing.T) {
	const header, end = "cat > output.txt <<'EOF'\n", "\nEOF"
	shell := header + strings.Repeat("文", (centerprotocol.MaxShellBytes-len(header)-len(end))/len("文"))
	shell += strings.Repeat("x", centerprotocol.MaxShellBytes-len(shell)-len(end)) + end
	testSessionJob(t, centerprotocol.ToolExecCommand, centerpolicy.OperationShell, shell)
}

func TestExecCommandRejectsInvalidIntent(t *testing.T) {
	tool := taskTools{jobs: &JobClient{}, control: &toolClient{}}
	for _, intent := range []string{"", "two\nlines", strings.Repeat("测", centerprotocol.MaxExecIntentChars+1)} {
		args, err := json.Marshal(map[string]string{"executor_id": "node-a", "shell": "pwd", "intent": intent})
		if err != nil {
			t.Fatal(err)
		}
		delivery := engine.Delivery{Message: engine.Message{ToolName: centerprotocol.ToolExecCommand, Payload: args}}
		_, err = tool.runTool(t.Context(), engine.AgentRef{}, delivery)
		if err == nil || !strings.Contains(err.Error(), "invalid tool arguments: intent") {
			t.Fatalf("expected intent validation before submission, got %v", err)
		}
	}
}

func testSessionJob(t *testing.T, tool, operation, input string) {
	t.Helper()
	const intent = "写入测试文件以验证 heredoc 内容"
	arguments := map[string]string{"executor_id": "node-a", operation: input}
	if tool == centerprotocol.ToolExecCommand {
		arguments["intent"] = intent
	}
	args, err := json.Marshal(arguments)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_BASE_URL", "https://ambient.invalid/v1")
	t.Setenv("OPENAI_API_KEY", "ambient")
	var calls atomic.Int32
	var gotBody map[string]any
	var history []centerprotocol.ToolCallUpdate
	jobsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/agent-tools/history" {
			var q struct {
				centerprotocol.ChatRef
				centerprotocol.ToolCallUpdate
			}
			dec := json.NewDecoder(r.Body)
			dec.DisallowUnknownFields()
			if dec.Decode(&q) != nil || q.WorkspaceID != "ws1" || q.AgentID != "agent" || r.Header.Get("X-Zeroloop-Source-Event") == "" {
				http.Error(w, "invalid history", http.StatusBadRequest)
				return
			}
			history = append(history, q.ToolCallUpdate)
			_, _ = io.WriteString(w, "{}")
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/jobs" {
			http.Error(w, "path", 404)
			return
		}
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if json.Unmarshal(raw, &gotBody) != nil {
			http.Error(w, "json", 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"id":%q,"state":"queued"}`, gotBody["id"])
	}))
	defer jobsSrv.Close()

	_, signKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	dataKey := make([]byte, 32)
	rand.Read(dataKey)
	model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "path", 404)
			return
		}
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			fmt.Fprintf(w, `{"id":"c","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"queued","tool_calls":[{"type":"function","id":"call_task","function":{"name":%q,"arguments":%q}}]}}]}`, tool, args)
			return
		}
		fmt.Fprintf(w, `{"id":"c","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"done","tool_calls":[{"type":"function","id":"call_wait","function":{"name":"wait","arguments":"{}"}}]}}]}`)
	}))
	defer model.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: model.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		Provider: "chat", BaseURL: model.URL + "/v1", Model: "fixture", CAFile: ca, Timeout: 5 * time.Second,
		Jobs: &JobClient{
			WorkerID: "worker-a", HTTP: jobsSrv.Client(), BaseURL: jobsSrv.URL, SignKey: signKey,
			KeyService: jobFixture{key: dataKey},
		},
	}
	if tool == centerprotocol.ToolExecCommand {
		cfg.ToolHTTP, cfg.ToolBaseURL = jobsSrv.Client(), jobsSrv.URL
	}
	ctx := t.Context()
	sess, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	owner := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-a"}
	got, err := sess.testMessage(ctx, "ws1", "agent", "submit job", owner)
	if err != nil || !strings.Contains(got, "done") {
		t.Fatalf("turn: %q %v", got, err)
	}
	if gotBody["executor_id"] != "node-a" {
		t.Fatalf("submit body: %+v", gotBody)
	}
	if tool == centerprotocol.ToolExecCommand {
		if len(history) != 2 || history[0].State != centerprotocol.ToolRunning ||
			history[1].State != centerprotocol.ToolCompleted || history[0].ID != history[1].ID ||
			history[0].Intent != intent || history[1].Intent != intent ||
			history[1].Name != tool || history[1].ExecutorID != "node-a" || history[1].JobID != gotBody["id"] {
			t.Fatalf("unexpected tool history: %+v", history)
		}
	}
	contentRef, _ := gotBody["content_ref"].(string)
	if contentRef == "" || contentRef == input {
		t.Fatalf("content_ref must be opaque: %+v", gotBody)
	}
	auth, _ := gotBody["authorization"].(map[string]any)
	if auth["Operation"] != operation {
		t.Fatalf("authorization: %+v", auth)
	}
	if env, _ := gotBody["envelope"].(map[string]any); env == nil || env["signature"] == nil {
		t.Fatalf("missing envelope: %+v", gotBody)
	}
	sealedRaw, err := json.Marshal(gotBody["sealed"])
	if err != nil {
		t.Fatal(err)
	}
	var sealed centersecret.Envelope
	if json.Unmarshal(sealedRaw, &sealed) != nil {
		t.Fatalf("sealed: %s", sealedRaw)
	}
	plain, err := centersecret.Decrypt(dataKey, sealed)
	if err != nil || string(plain) != input {
		t.Fatalf("sealed input mismatch: got %d bytes, want %d, error %v", len(plain), len(input), err)
	}
	if centertask.HashContent(sealed.Ciphertext) == ([32]byte{}) {
		t.Fatal("empty content hash")
	}
}

type jobFixture struct {
	JobKeyService
	key []byte
}

func (f jobFixture) SealInput(_ context.Context, _ keyservice.Job, _ string, plaintext []byte) (centersecret.Envelope, error) {
	env, err := centersecret.Encrypt(f.key, plaintext)
	env.WrappedKey = []byte("vault:v1:fixture")
	return env, err
}

func TestJobWaitCursorAndUnknown(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q toolRequest
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil {
			t.Error(err)
			w.WriteHeader(400)
			return
		}
		j := centerprotocol.Job{State: centerprotocol.Accepted, CancelRequested: true}
		switch calls.Add(1) {
		case 1:
			if q.WaitMS != 0 {
				t.Error("initial read waited")
			}
		case 2:
			if q.WaitMS != centerprotocol.MaxJobWaitMS || !q.Unchanged(j) {
				t.Errorf("missing wait cursor %+v", q)
			}
			j.State = centerprotocol.ResultUnknown
			if q.Unchanged(j) {
				t.Error("unknown must never wait")
			}
		default:
			t.Error("repeated read after uncertainty")
			w.WriteHeader(400)
			return
		}
		_ = json.NewEncoder(w).Encode(centerprotocol.JobRead{Job: j})
	}))
	defer srv.Close()
	tool := taskTools{jobs: &JobClient{KeyService: jobFixture{}}, control: &toolClient{http: srv.Client(), base: srv.URL}}
	_, err := tool.readJob(t.Context(), "source", toolRequest{JobID: "job"}, 0, 128, execCommandWait, true)
	if err != nil || calls.Load() != 2 {
		t.Fatalf("calls=%d err=%v", calls.Load(), err)
	}
}
