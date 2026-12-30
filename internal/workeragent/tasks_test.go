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

func TestSessionSubmitsLargeShellScript(t *testing.T) {
	const header, end = "cat > output.txt <<'EOF'\n", "\nEOF"
	shell := header + strings.Repeat("文", (centerprotocol.MaxShellBytes-len(header)-len(end))/len("文"))
	shell += strings.Repeat("x", centerprotocol.MaxShellBytes-len(shell)-len(end)) + end
	testSessionJob(t, centerprotocol.ToolExecCommand, centerpolicy.OperationShell, shell, false)
}

func TestExecCommandRejectsInvalidIntent(t *testing.T) {
	tool := agentTools{jobs: &JobClient{}, control: &toolClient{}}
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

func TestSessionUncertainSubmissionPreservesJob(t *testing.T) {
	testSessionJob(t, centerprotocol.ToolExecCommand, centerpolicy.OperationShell, "pwd", true)
}

func TestSessionFileToolJobs(t *testing.T) {
	for _, tool := range []string{centerprotocol.ToolReadFile, centerprotocol.ToolEditFile} {
		t.Run(tool, func(t *testing.T) { testSessionJob(t, tool, centerpolicy.OperationShell, "", false) })
	}
	t.Run("uncertain edit", func(t *testing.T) {
		testSessionJob(t, centerprotocol.ToolEditFile, centerpolicy.OperationShell, "", true)
	})
}

func testSessionJob(t *testing.T, tool, operation, input string, interrupted bool) {
	t.Helper()
	const intent = "写入测试文件以验证 heredoc 内容"
	arguments := map[string]any{"executor_id": "node-a", "intent": intent}
	if tool == centerprotocol.ToolExecCommand {
		arguments[operation] = input
	} else {
		var r centerprotocol.FileRequest
		if tool == centerprotocol.ToolReadFile {
			r.Ranges = []centerprotocol.FileRange{{Path: "a b.txt", Start: 1, End: 10}, {Path: "c", Start: 4, End: 5}}
			arguments["ranges"] = r.Ranges
		} else {
			next := "replacement"
			r.Path = "a b.txt"
			r.Version = strings.Repeat("c", 64)
			r.Edits = []centerprotocol.FileEdit{{Old: "previous", New: &next}, {Old: "other", New: &next}}
			arguments["path"], arguments["version"], arguments["edits"] = r.Path, r.Version, r.Edits
		}
		var err error
		input, err = centerprotocol.EncodeFileJob(tool, r)
		if err != nil {
			t.Fatal(err)
		}
	}
	args, err := json.Marshal(arguments)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENAI_BASE_URL", "https://ambient.invalid/v1")
	t.Setenv("OPENAI_API_KEY", "ambient")
	var calls atomic.Int32
	var submits, replies atomic.Int32
	modelResults := make(chan map[string]string, 1)
	var gotBody map[string]any
	var history []centerprotocol.ToolCallUpdate
	jobsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/agent-tools/send_to" {
			want := "queued"
			if replies.Add(1) == 2 {
				want = "done"
			}
			checkTextReply(t, w, r, want)
			return
		}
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
		if interrupted && r.URL.Path == "/v1/agent-tools/"+centerprotocol.ToolReadJob && submits.Load() != 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/jobs" {
			http.Error(w, "path", 404)
			return
		}
		if submits.Add(1) != 1 {
			t.Error("unexpected duplicate submission")
			w.WriteHeader(409)
			return
		}
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if json.Unmarshal(raw, &gotBody) != nil {
			http.Error(w, "json", 400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if interrupted {
			io.WriteString(w, `{"id":`)
			return
		}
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
		if n == 2 {
			var request struct {
				Messages []struct {
					Role    string          `json:"role"`
					Content json.RawMessage `json:"content"`
					CallID  string          `json:"tool_call_id"`
				} `json:"messages"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			for _, msg := range request.Messages {
				if msg.Role != "tool" || msg.CallID != "call_task" {
					continue
				}
				var body string
				var result map[string]string
				if json.Unmarshal(msg.Content, &body) != nil || json.Unmarshal([]byte(body), &result) != nil {
					t.Error("invalid tool result")
					break
				}
				modelResults <- result
				break
			}
		}
		fmt.Fprintf(w, `{"id":"c","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"done","tool_calls":[{"type":"function","id":"call_wait","function":{"name":"wait","arguments":"{\"intent\":\"Wait for input\"}"}}]}}]}`)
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
	cfg.ReplyKeys = testReplyKeys{}
	cfg.ToolHTTP, cfg.ToolBaseURL = jobsSrv.Client(), jobsSrv.URL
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
	if replies.Load() != 2 {
		t.Errorf("got %d replies", replies.Load())
	}
	if submits.Load() != 1 {
		t.Fatalf("expected one submission, got %d", submits.Load())
	}
	select {
	case result := <-modelResults:
		want := "accepted"
		if interrupted {
			want = "unknown"
		}
		if result["job_id"] != gotBody["id"] || result["submission"] != want || result["executor_id"] != "node-a" {
			t.Fatalf("unexpected model result: %v", result)
		}
		if interrupted && result["guidance"] == "" {
			t.Fatal("missing recovery instruction")
		}
		if !interrupted && result["output_status"] != "unavailable" {
			t.Fatal("missing output status")
		}
	default:
		t.Fatal("model did not receive tool result")
	}
	if gotBody["executor_id"] != "node-a" {
		t.Fatalf("submit body: %+v", gotBody)
	}
	if len(history) != 3 || history[2].Name != "wait" || history[2].Intent != "Wait for input" || history[0].State != centerprotocol.ToolRunning ||
		history[1].State != centerprotocol.ToolCompleted || history[0].ID != history[1].ID ||
		history[0].Intent != intent || history[1].Intent != intent ||
		history[1].Name != tool || history[1].ExecutorID != "node-a" || history[1].JobID != gotBody["id"] {
		t.Fatalf("unexpected tool history: %+v", history)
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
	tool := agentTools{jobs: &JobClient{KeyService: jobFixture{}}, control: &toolClient{http: srv.Client(), base: srv.URL}}
	_, err := tool.readJob(t.Context(), "source", toolRequest{JobID: "job"}, 0, 128, execCommandWait, true)
	if err != nil || calls.Load() != 2 {
		t.Fatalf("calls=%d err=%v", calls.Load(), err)
	}
}

func TestSubmissionReconciliation(t *testing.T) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		code  int
		body  string
		found bool
		want  string
	}{
		{"interrupted", 200, `{"id":`, false, "unknown"},
		{"wrong ID", 200, `{"id":"other"}`, false, "unknown"},
		{"service unavailable", 503, "", false, "unknown"},
		{"recovered", 200, `{"id":`, true, "accepted"},
		{"rejected", 403, "", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var submits atomic.Int32
			d := engine.Delivery{ID: "delivery", SourceEventID: "source"}
			q := toolRequest{ChatRef: centerprotocol.ChatRef{WorkspaceID: "ws", AgentID: "agent"}, ExecutorID: "node-a"}
			id := deliveryJobID(q.WorkspaceID, q.AgentID, d.ID)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/v1/jobs" {
					submits.Add(1)
					w.WriteHeader(tc.code)
					io.WriteString(w, tc.body)
					return
				}
				if submits.Load() == 0 {
					w.WriteHeader(404)
					return
				}
				if !tc.found {
					w.WriteHeader(503)
					return
				}
				json.NewEncoder(w).Encode(centerprotocol.JobRead{Job: centerprotocol.Job{Spec: centerprotocol.JobSpec{ID: id, ExecutorID: q.ExecutorID}}})
			}))
			defer srv.Close()
			tool := agentTools{jobs: &JobClient{HTTP: srv.Client(), BaseURL: srv.URL, WorkerID: "worker-a", SignKey: key, KeyService: jobFixture{key: make([]byte, 32)}}, control: &toolClient{http: srv.Client(), base: srv.URL}}
			submit := func() (map[string]string, error) {
				return tool.submitJob(t.Context(), d, q, "uptime")
			}
			got, err := submit()
			if tc.want == "" {
				if err != toolHTTPError(tc.code) {
					t.Fatalf("expected rejection, got %v", err)
				}
			} else if err != nil || got["submission"] != tc.want || got["job_id"] != id {
				t.Fatalf("result=%v err=%v", got, err)
			}
			if tc.found {
				if again, err := submit(); err != nil || again["job_id"] != id {
					t.Fatalf("replay=%v err=%v", again, err)
				}
			}
			if submits.Load() != 1 {
				t.Fatalf("submitted %d times", submits.Load())
			}
		})
	}
}

func TestOutputPageUTF8(t *testing.T) {
	text := "中文🙂end"
	for size := 1; size <= 8; size++ {
		var got strings.Builder
		for offset := 0; offset < len(text); {
			chunk, next := outputPage([]byte(text), offset, size, true)
			if next <= offset || next-offset > size+3 {
				t.Fatalf("size=%d offset=%d next=%d", size, offset, next)
			}
			got.WriteString(chunk)
			offset = next
		}
		if got.String() != text {
			t.Fatalf("size %d: %q", size, got.String())
		}
	}
	if chunk, next := outputPage([]byte("a中")[:3], 0, 8, false); chunk != "a" || next != 1 {
		t.Fatalf("incomplete tail %q %d", chunk, next)
	}
	if chunk, next := outputPage([]byte{0xff}, 0, 1, true); chunk != "�" || next != 1 {
		t.Fatalf("invalid byte %q %d", chunk, next)
	}
}

type finalOutputFixture struct {
	JobKeyService
	data []byte
}

func (f finalOutputFixture) Read(context.Context, centerpolicy.Subject, keyservice.Job) ([]byte, error) {
	return f.data, nil
}

func TestFinishedOutputPages(t *testing.T) {
	text := strings.Repeat("a", 2047) + "中文🙂" + strings.Repeat("b", 4096) + "tail"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q toolRequest
		if err := json.NewDecoder(r.Body).Decode(&q); err != nil || q.WaitMS != 0 {
			t.Errorf("unexpected wait: %+v %v", q, err)
		}
		json.NewEncoder(w).Encode(centerprotocol.JobRead{Job: centerprotocol.Job{State: centerprotocol.Finished, Spec: centerprotocol.JobSpec{ID: "job"}, Result: centerprotocol.Result{LogsRef: "final"}}})
	}))
	defer srv.Close()
	tool := agentTools{jobs: &JobClient{KeyService: finalOutputFixture{data: []byte(text)}}, control: &toolClient{http: srv.Client(), base: srv.URL}}
	var got strings.Builder
	for offset := 0; ; {
		result, err := tool.readJob(t.Context(), "source", toolRequest{JobID: "job"}, offset, 2048, 0, offset == 0)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(result)
		if err != nil {
			t.Fatal(err)
		}
		var page struct {
			Output string `json:"output"`
			Next   int    `json:"next_offset"`
			EOF    bool   `json:"eof"`
			Bytes  int    `json:"output_bytes"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			t.Fatal(err)
		}
		if page.Bytes != len(text) || page.Next <= offset || page.EOF != (page.Next == len(text)) {
			t.Fatalf("invalid page at %d", offset)
		}
		got.WriteString(page.Output)
		if page.EOF {
			break
		}
		offset = page.Next
	}
	if got.String() != text {
		t.Fatal("lost output across pages")
	}
}

func TestControlToolsHaveIndependentCapacity(t *testing.T) {
	group := func(name string) string {
		return toolDeliveryGroup(engine.Delivery{Message: engine.Message{Kind: engine.ToolCall, ToolName: name}})
	}
	run, read, cancel := group("exec_command"), group("read_job"), group("cancel_job")
	if run == "" || read == "" || cancel == "" || run == read || run == cancel || read == cancel {
		t.Fatal("shared job control capacity")
	}
	for _, name := range []string{"jobs", "query_job_output", "list_executors"} {
		if group(name) != read {
			t.Errorf("%s should use query capacity", name)
		}
	}
	if file := group("read_file"); file == "" || file == run || file == read || file == cancel || group("edit_file") != file {
		t.Fatal("file operation grouping")
	}
}
