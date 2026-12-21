package workeragent

import (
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
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centertask"
)

func TestSessionRunRegisteredTaskReturnsJobID(t *testing.T) {
	t.Setenv("OPENAI_BASE_URL", "https://ambient.invalid/v1")
	t.Setenv("OPENAI_API_KEY", "ambient")
	var calls atomic.Int32
	var gotBody map[string]any
	jobsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/jobs" {
			http.Error(w, "path", 404)
			return
		}
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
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
	master := make([]byte, 32)
	if _, err := rand.Read(master); err != nil {
		t.Fatal(err)
	}
	var recipient [32]byte
	if _, err := rand.Read(recipient[:]); err != nil {
		t.Fatal(err)
	}
	model := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.Error(w, "path", 404)
			return
		}
		n := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			fmt.Fprintf(w, `{"id":"c","choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":"queued","tool_calls":[{"type":"function","id":"call_task","function":{"name":"run_registered_task","arguments":"{\"executor_id\":\"node-a\",\"task\":\"uptime\"}"}}]}}]}`)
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
			HTTP: jobsSrv.Client(), BaseURL: jobsSrv.URL, SignKey: signKey,
			SealMaster: master, SealRecipient: recipient,
		},
	}
	ctx := t.Context()
	sess, err := Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sess.Close(ctx)

	owner := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "user-a"}
	got, err := sess.testMessage(ctx, "ws1", "agent", "run uptime", owner)
	if err != nil || !strings.Contains(got, "done") {
		t.Fatalf("turn: %q %v", got, err)
	}
	if gotBody["executor_id"] != "node-a" {
		t.Fatalf("submit body: %+v", gotBody)
	}
	contentRef, _ := gotBody["content_ref"].(string)
	if contentRef == "" || contentRef == "uptime" {
		t.Fatalf("content_ref must be opaque: %+v", gotBody)
	}
	auth, _ := gotBody["authorization"].(map[string]any)
	if auth == nil {
		t.Fatalf("missing authorization: %+v", gotBody)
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
	plain, err := centersecret.Open(master, recipient, sealed)
	if err != nil || string(plain) != "uptime" {
		t.Fatalf("open sealed: %q %v", plain, err)
	}
	if centertask.HashContent(sealed.Ciphertext) == ([32]byte{}) {
		t.Fatal("empty content hash")
	}
}
