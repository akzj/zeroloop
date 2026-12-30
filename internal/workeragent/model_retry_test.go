package workeragent

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/pkg/engine"
	"github.com/akzj/zeroloop/pkg/engine/modelcontext"
	"github.com/openai/openai-go/v4"
)

func TestModelRetryRecoversBeforeNotice(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/agent-tools/history" {
			if calls.Load() != 2 {
				t.Error("unexpected history before recovery")
			}
			io.WriteString(w, `{}`)
			return
		}
		if r.URL.Path != "/v1/responses" {
			t.Errorf("unexpected side effect: %s", r.URL.Path)
			w.WriteHeader(400)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			w.WriteHeader(429)
			io.WriteString(w, `{"error":{"message":"private detail"}}`)
			return
		}
		io.WriteString(w, `{"id":"ok","status":"completed","output":[{"type":"function_call","call_id":"wait","name":"wait","arguments":"{\"intent\":\"Wait for input\"}"}]}`)
	}))
	defer server.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(t.Context(), Config{Provider: "responses", BaseURL: server.URL + "/v1", Model: "fixture", CAFile: ca, Timeout: time.Second, ToolHTTP: server.Client(), ToolBaseURL: server.URL})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close(t.Context())
	if _, err := s.testMessage(t.Context(), "ws", "agent", "hello", centerpolicy.Subject{}); err != nil || calls.Load() != 2 {
		t.Fatalf("calls=%d err=%v", calls.Load(), err)
	}
}

func TestModelRetryClassification(t *testing.T) {
	for _, tc := range []struct {
		status      int
		after, code string
		retry       bool
	}{
		{401, "", centerprotocol.FailureModelRejected, false},
		{408, "", centerprotocol.FailureModelTimeout, true},
		{429, "61", centerprotocol.FailureModelRate, false},
		{503, "3", centerprotocol.FailureModelUnavailable, true},
	} {
		h := http.Header{}
		h.Set("Retry-After", tc.after)
		f := classifyModelError(&openai.Error{StatusCode: tc.status, Response: &http.Response{Header: h}})
		if f.code != tc.code || f.retry != tc.retry || f.status != tc.status || (tc.after == "3" && f.delay != 3*time.Second) {
			t.Errorf("HTTP %d: %+v", tc.status, f)
		}
	}
}

type retryModel struct {
	calls atomic.Int32
}

func (m *retryModel) Generate(context.Context, engine.ModelInput) (engine.ModelOutput, error) {
	m.calls.Add(1)
	return engine.ModelOutput{Exchange: modelcontext.Exchange{Request: []byte("{}")}}, &openai.Error{StatusCode: 503, Response: &http.Response{Header: http.Header{"Retry-After": {"30"}}}}
}

func TestCancelModelRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		m := &retryModel{}
		guard := guardedModel{Model: m}
		done := make(chan error, 1)
		go func() { _, err := guard.Generate(ctx, engine.ModelInput{}); done <- err }()
		synctest.Wait()
		cancel()
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) || m.calls.Load() != 1 {
				t.Fatalf("calls=%d err=%v", m.calls.Load(), err)
			}
		case <-time.After(time.Second):
			t.Fatal("cancellation did not interrupt backoff")
		}
	})
}

func TestRecoveryProbePolicy(t *testing.T) {
	m := &retryModel{}
	guard := guardedModel{Model: m}
	_, err := guard.Generate(t.Context(), engine.ModelInput{RecoveryProbe: true})
	var transient transientFailure
	if m.calls.Load() != 1 || !errors.As(err, &transient) || transient.RecoveryDelay() != 30*time.Second {
		t.Fatalf("probe calls=%d err=%v", m.calls.Load(), err)
	}
	for _, tc := range []struct {
		status  int
		forbid  bool
		recover bool
	}{{429, false, true}, {503, true, false}, {401, false, false}} {
		h := http.Header{"Retry-After": {"120"}}
		if tc.forbid {
			h.Set("x-should-retry", "false")
		}
		f := classifyModelError(&openai.Error{StatusCode: tc.status, Response: &http.Response{Header: h}})
		if f.retry || f.recoverable != tc.recover || f.delay != 2*time.Minute {
			t.Errorf("%d: %+v", tc.status, f)
		}
	}
}

// TestLiveModelEval never attaches job or messaging tools.
func TestLiveModelEval(t *testing.T) {
	if os.Getenv("ZEROLOOP_LIVE_EVAL") != "1" {
		t.Skip("paid evaluation disabled")
	}
	model, _, closeModel, err := directModel(Config{Provider: "responses", BaseURL: os.Getenv("ZEROLOOP_EVAL_BASE_URL"), Model: os.Getenv("ZEROLOOP_EVAL_MODEL"), APIKeyEnv: "ZEROLOOP_EVAL_API_KEY", Timeout: 2 * time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	defer closeModel()
	input := compactFixture()
	input.LastModelInputThrough = 0
	input.Turn = 1
	input.History.(imageTestHistory)[0].Message.Payload = []byte(`"Call wait now. No other action is needed."`)
	start := time.Now()
	out, err := model.Generate(t.Context(), input)
	if err != nil {
		t.Fatal(classifyModelError(err).code)
	}
	if len(out.Messages) == 0 || out.Messages[len(out.Messages)-1].Kind != engine.Wait {
		t.Fatal("model did not wait")
	}
	t.Logf("elapsed=%s usage=%+v", time.Since(start), out.Usage)
}

func TestTransportRetryClassification(t *testing.T) {
	for _, tc := range []struct {
		err   error
		retry bool
	}{
		{&modelTransportError{errors.New("connection interrupted")}, true},
		{&modelTransportError{&net.DNSError{IsNotFound: true}}, false},
		{&modelTransportError{&tls.CertificateVerificationError{Err: errors.New("untrusted")}}, false},
		{errors.New("local validation failed"), false},
	} {
		err := &url.Error{Op: "Post", Err: tc.err}
		if f := classifyModelError(err); f.retry != tc.retry {
			t.Errorf("got %+v for %T", f, tc.err)
		}
	}
}
