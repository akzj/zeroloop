package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerenroll"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centeroidc/statewire"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centerstoreunix"
	"github.com/akzj/zeroloop/internal/centerworker"
	"github.com/akzj/zeroloop/protocol"
)

func TestChatAPIRequiresLoginAndOwnsTranscript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires private Unix sockets")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("/tmp", "zl-chat-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "store.sock")
	store, err := centerstore.OpenJSON(filepath.Join(dir, "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := centerstoreunix.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	sessions := new(centeroidc.MemorySessions)
	mux.Handle(statewire.Prefix, statewire.Routes(new(centeroidc.MemoryFlows), sessions))
	mux.Handle("/", centerstoreunix.Handler(store))
	backend := &http.Server{Handler: mux, ReadHeaderTimeout: time.Second}
	go backend.Serve(l)
	defer backend.Close()

	idp := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/.well-known/openid-configuration" {
			http.NotFound(w, r)
			return
		}
		issuer := "https://" + r.Host
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": issuer, "authorization_endpoint": issuer + "/auth",
			"token_endpoint": issuer + "/token", "jwks_uri": issuer + "/jwks",
		})
	}))
	defer idp.Close()

	write := func(name, typ string, raw []byte) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: raw}), 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	now := time.Now()
	caPub, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTpl, caTpl, caPub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serverTpl := &x509.Certificate{SerialNumber: big.NewInt(2), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Minute), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	serverDER, err := x509.CreateCertificate(rand.Reader, serverTpl, ca, pub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	caKeyDER, err := x509.MarshalPKCS8PrivateKey(caKey)
	if err != nil {
		t.Fatal(err)
	}
	ports := make([]string, 4)
	for i := range ports {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		ports[i] = ln.Addr().String()
		ln.Close()
	}
	cert, keyPath := write("server.pem", "CERTIFICATE", serverDER), write("server-key.pem", "PRIVATE KEY", keyDER)
	caPath, caKeyPath := write("ca.pem", "CERTIFICATE", caDER), write("ca-key.pem", "PRIVATE KEY", caKeyDER)
	cfg := config{
		CenterID: "local-center", StoreSocket: path,
		Web: listenerConfig{ports[0], cert, keyPath}, Executor: listenerConfig{ports[1], cert, keyPath},
		Enrollment: listenerConfig{ports[2], cert, keyPath}, Worker: listenerConfig{ports[3], cert, keyPath},
		ExecutorCA: caPath, ExecutorDomain: "edge.fixture",
		EnrollmentCA: caPath, EnrollmentCAKey: caKeyPath,
		WebOrigin: "https://" + ports[0], OIDCIssuer: idp.URL, OIDCClientID: "fixture", OIDCSecretEnv: "ZEROLOOP_TEST_OIDC_SECRET",
		Admins: []struct {
			Issuer string `json:"issuer"`
			ID     string `json:"id"`
		}{{Issuer: idp.URL, ID: "user-a"}},
	}
	t.Setenv(cfg.OIDCSecretEnv, "fixture-only")
	hostDone := make(chan error, 1)
	go func() { hostDone <- run(ctx, cfg, idp.Client(), "") }()
	defer func() {
		cancel()
		if err := <-hostDone; err != nil {
			t.Error(err)
		}
	}()

	roots := x509.NewCertPool()
	roots.AddCert(ca)
	tr := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 3 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

	waitReady := func() {
		t.Helper()
		for {
			res, err := client.Get(cfg.WebOrigin + "/auth/login")
			if err == nil {
				res.Body.Close()
				return
			}
			select {
			case <-ctx.Done():
				t.Fatal(err)
			case <-time.After(15 * time.Millisecond):
			}
		}
	}
	waitReady()

	res, err := client.Get(cfg.WebOrigin + "/v1/workspaces")
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated list: %d", res.StatusCode)
	}

	secret := strings.Repeat("s", 43)
	wire := statewire.NewClient(path)
	defer wire.CloseIdleConnections()
	owner := centerpolicy.Subject{Issuer: idp.URL, ID: "user-a"}
	if err := wire.Replace(ctx, [32]byte{}, sha256.Sum256([]byte(secret)), centeroidc.Session{Subject: owner, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	otherSecret := strings.Repeat("t", 43)
	other := centerpolicy.Subject{Issuer: idp.URL, ID: "user-b"}
	if err := wire.Replace(ctx, [32]byte{}, sha256.Sum256([]byte(otherSecret)), centeroidc.Session{Subject: other, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}

	localCA, _, err := centerenroll.LoadLocalCA(caPath, caKeyPath, cfg.ExecutorDomain)
	if err != nil {
		t.Fatal(err)
	}
	workerPub, workerKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	workerDER, err := localCA.IssueWorker(ctx, "worker-a", workerPub)
	if err != nil {
		t.Fatal(err)
	}
	workerLeaf, err := x509.ParseCertificate(workerDER)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RegisterWorker(ctx, "worker-a", centeridentity.PublicKeyHash(workerLeaf)); err != nil {
		t.Fatal(err)
	}
	workerTLS := &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{{Certificate: [][]byte{workerDER}, PrivateKey: workerKey}},
		RootCAs:      roots,
	}
	workerHTTP := &http.Client{Transport: &http.Transport{TLSClientConfig: workerTLS}, Timeout: 5 * time.Second}
	defer workerHTTP.CloseIdleConnections()
	workerDone := make(chan error, 1)
	startWorker := make(chan struct{})
	inbox := make(chan centerstore.InboxDelivery, 1)
	go func() {
		select {
		case <-startWorker:
		case <-ctx.Done():
			workerDone <- ctx.Err()
			return
		}
		workerDone <- (&centerworker.Client{
			HTTP: workerHTTP, BaseURL: "https://" + cfg.Worker.Address, Post: func(_ context.Context, msg centerstore.InboxDelivery) error { inbox <- msg; return nil },
			InspectContext: func(_ context.Context, ws protocol.WorkspaceID, ids []protocol.AgentID) []protocol.AgentContext {
				if ws != "ws1" || len(ids) != 1 || ids[0] != "agent" {
					t.Errorf("context request: %q, %v", ws, ids)
				}
				return []protocol.AgentContext{
					{AgentID: "agent", InputTokens: 500, OutputTokens: 40, TotalTokens: 540, ContextWindow: 272000},
					{AgentID: "unrequested", TotalTokens: 99},
				}
			},
		}).Run(ctx)
	}()
	defer func() { cancel(); <-workerDone }()

	authed := func(cookie string) *http.Client {
		return &http.Client{
			Transport: tr,
			Timeout:   5 * time.Second,
			Jar:       cookieJar(cfg.WebOrigin, cookie),
		}
	}
	ownerClient := authed(secret)
	otherClient := authed(otherSecret)

	doJSON := func(c *http.Client, method, url, body string, want int) []byte {
		t.Helper()
		var rdr io.Reader
		if body != "" {
			rdr = bytes.NewReader([]byte(body))
		}
		req, err := http.NewRequestWithContext(ctx, method, url, rdr)
		if err != nil {
			t.Fatal(err)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
		if res.StatusCode != want {
			t.Fatalf("%s %s -> %d (%s)", method, url, res.StatusCode, data)
		}
		return data
	}

	doJSON(client, http.MethodPost, cfg.WebOrigin+"/v1/admin/workers", `{"id":"worker-b"}`, http.StatusUnauthorized)
	doJSON(otherClient, http.MethodPost, cfg.WebOrigin+"/v1/admin/workers", `{"id":"worker-b"}`, http.StatusForbidden)
	issued := doJSON(ownerClient, http.MethodPost, cfg.WebOrigin+"/v1/admin/workers", `{"id":"worker-b"}`, http.StatusOK)
	var workerCreds struct {
		ID             string `json:"id"`
		CertificatePEM string `json:"certificate_pem"`
		KeyPEM         string `json:"key_pem"`
		SignKeyPEM     string `json:"sign_key_pem"`
	}
	if json.Unmarshal(issued, &workerCreds) != nil || workerCreds.ID != "worker-b" ||
		!strings.Contains(workerCreds.CertificatePEM, "CERTIFICATE") || !strings.Contains(workerCreds.KeyPEM, "PRIVATE KEY") ||
		!strings.Contains(workerCreds.SignKeyPEM, "PRIVATE KEY") {
		t.Fatalf("admin worker issue: %s", issued)
	}
	doJSON(ownerClient, http.MethodPost, cfg.WebOrigin+"/v1/admin/workers", `{"id":"worker-b"}`, http.StatusConflict)

	doJSON(ownerClient, http.MethodPost, cfg.WebOrigin+"/v1/workspaces", `{"id":"ws1"}`, http.StatusOK)
	doJSON(ownerClient, http.MethodPost, cfg.WebOrigin+"/v1/workspaces/ws1/agents", `{"id":"agent","name":"bot"}`, http.StatusOK)
	doJSON(otherClient, http.MethodPost, cfg.WebOrigin+"/v1/workspaces/ws1/agents", `{"id":"x","name":"x"}`, http.StatusNotFound)

	chatURL := cfg.WebOrigin + "/v1/workspaces/ws1/agents/agent/messages"
	raw := doJSON(ownerClient, http.MethodPost, chatURL, `{"id":"event-1","text":"hello"}`, http.StatusAccepted)
	var queued centerstore.ChatMessage
	if json.Unmarshal(raw, &queued) != nil || queued.ID != "event-1" || queued.Delivery != "pending" || queued.WorkspaceSeq != 1 || queued.AgentSeq != 1 {
		t.Fatalf("receipt: %s", raw)
	}
	close(startWorker)
	select {
	case msg := <-inbox:
		if msg.Event.ID != "chat:"+queued.ID || string(msg.Event.Payload) != `"hello"` || msg.WorkspaceSeq != 1 || msg.AgentSeq != 1 {
			t.Fatalf("worker inbox: %+v", msg)
		}
	case <-ctx.Done():
		t.Fatal("pending event was not delivered")
	}

	send, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+cfg.Worker.Address+"/v1/agent-tools/send_to",
		strings.NewReader(`{"workspace_id":"ws1","agent_id":"agent","id":"user","message":"worker: hello","delivery_id":"1"}`))
	if err != nil {
		t.Fatal(err)
	}
	send.Header.Set("X-Zeroloop-Source-Event", queued.ID)
	res, err = workerHTTP.Do(send)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("send_to status: %d", res.StatusCode)
	}
	raw = doJSON(ownerClient, http.MethodGet, chatURL, "", http.StatusOK)
	var msgs []centerstore.ChatMessage
	if json.Unmarshal(raw, &msgs) != nil || len(msgs) != 2 || msgs[0].Kind != centerstore.ChatUser ||
		msgs[1].Kind != centerstore.ChatAssistant || msgs[1].Text != "worker: hello" {
		t.Fatalf("transcript: %s", raw)
	}
	doJSON(otherClient, http.MethodGet, cfg.WebOrigin+"/v1/workspaces/ws1/agents/agent/messages", "", http.StatusNotFound)

	historyURL := cfg.WebOrigin + "/v1/workspaces/ws1/agents/agent/tool-calls"
	doJSON(otherClient, http.MethodGet, historyURL, "", http.StatusNotFound)
	doJSON(client, http.MethodGet, historyURL, "", http.StatusUnauthorized)
	if body := doJSON(ownerClient, http.MethodGet, historyURL, "", http.StatusOK); string(bytes.TrimSpace(body)) != "[]" {
		t.Fatalf("empty tool history: %s", body)
	}
	traceURL := "https://" + cfg.Worker.Address + "/v1/agent-tools/history"
	for _, attempt := range []struct {
		state, origin string
		status        int
	}{
		{"running", "unknown-event", http.StatusNotFound},
		{"running", queued.ID, http.StatusOK},
		{"completed", queued.ID, http.StatusOK},
		{"running", queued.ID, http.StatusOK},
	} {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, traceURL,
			strings.NewReader(fmt.Sprintf(`{"workspace_id":"ws1","agent_id":"agent","id":"1","name":"send_to","recipient":"user","state":%q}`, attempt.state)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("X-Zeroloop-Source-Event", attempt.origin)
		resp, err := workerHTTP.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != attempt.status {
			t.Fatalf("record tool call: got %d want %d", resp.StatusCode, attempt.status)
		}
	}
	var calls []centerstore.ToolCall
	raw = doJSON(ownerClient, http.MethodGet, historyURL, "", http.StatusOK)
	if json.Unmarshal(raw, &calls) != nil || len(calls) != 1 || calls[0].State != centerstore.ToolCompleted ||
		calls[0].Recipient != "user" || calls[0].FinishedAt.IsZero() {
		t.Fatalf("tool call history: %s", raw)
	}

	statusURL := cfg.WebOrigin + "/v1/agent-state"
	doJSON(client, http.MethodGet, statusURL, "", http.StatusUnauthorized)
	workerStatusURL := "https://" + cfg.Worker.Address + "/v1/agent-state"
	statusBody := func(state string) string {
		return fmt.Sprintf(`{"workspace_id":"ws1","agent_id":"agent","state":%q}`, state)
	}
	doJSON(workerHTTP, http.MethodPost, workerStatusURL, statusBody("waiting"), http.StatusNoContent)
	doJSON(workerHTTP, http.MethodPost, workerStatusURL, statusBody("invalid"), http.StatusBadRequest)
	streamCtx, stopStream := context.WithTimeout(ctx, 3*time.Second)
	defer stopStream()
	streamReq, err := http.NewRequestWithContext(streamCtx, http.MethodGet, statusURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := ownerClient.Do(streamReq)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	if stream.StatusCode != http.StatusOK || stream.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("agent status stream: %d %s", stream.StatusCode, stream.Header.Get("Content-Type"))
	}
	reader := bufio.NewReader(stream.Body)
	readFrame := func(want string) {
		t.Helper()
		line, err := reader.ReadString('\n')
		if err != nil || strings.TrimSpace(line) != want {
			t.Fatalf("state frame: %q %v, want %q", line, err, want)
		}
		if line, err := reader.ReadString('\n'); err != nil || line != "\n" {
			t.Fatalf("state frame terminator: %q %v", line, err)
		}
	}
	readFrame(": connected")
	for _, state := range []string{"running", "compacting", "waiting", "stopped"} {
		doJSON(workerHTTP, http.MethodPost, workerStatusURL, statusBody(state), http.StatusNoContent)
		readFrame("data: " + statusBody(state))
	}

	contextURL := cfg.WebOrigin + "/v1/workspaces/ws1/context-usage"
	doJSON(client, http.MethodGet, contextURL, "", http.StatusUnauthorized)
	doJSON(otherClient, http.MethodGet, contextURL, "", http.StatusNotFound)
	raw = doJSON(ownerClient, http.MethodGet, contextURL, "", http.StatusOK)
	var usage []protocol.AgentContext
	if json.Unmarshal(raw, &usage) != nil || len(usage) != 1 || usage[0].AgentID != "agent" || usage[0].TotalTokens != 540 || usage[0].ContextWindow != 272000 {
		t.Fatalf("workspace context: %s", raw)
	}

	listed := doJSON(ownerClient, http.MethodGet, cfg.WebOrigin+"/v1/workspaces", "", http.StatusOK)
	if !bytes.Contains(listed, []byte(`"id":"ws1"`)) {
		t.Fatalf("list workspaces: %s", listed)
	}
}

type jar map[string][]*http.Cookie

func cookieJar(origin, secret string) http.CookieJar {
	u, _ := http.NewRequest(http.MethodGet, origin, nil)
	return jar{u.URL.Host: {{Name: "__Host-zl-session", Value: secret, Path: "/", Secure: true, HttpOnly: true}}}
}

func (j jar) SetCookies(u *url.URL, cookies []*http.Cookie) {
	j[u.Host] = append(j[u.Host], cookies...)
}
func (j jar) Cookies(u *url.URL) []*http.Cookie { return j[u.Host] }
