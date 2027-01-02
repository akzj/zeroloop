package center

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
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/event"
	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/store/rpc"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/internal/workeragent/centerworker"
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
	keyPath := filepath.Join(dir, "profile.key")
	catalogPath := filepath.Join(dir, "models.json")
	if err := os.WriteFile(keyPath, bytes.Repeat([]byte{5}, 32), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(catalogPath, []byte(`{"models":[{"model":"gpt-6.3-astra","base_url":"https://gpt.example/v1"},{"model":"deepseek-v4.1-flash","base_url":"https://ds.example/anthropic"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ZEROLOOP_LLM_KEY_FILE", keyPath)
	t.Setenv("ZEROLOOP_LLM_CATALOG", catalogPath)
	path := filepath.Join(dir, "store.sock")
	bus := event.NewBus()
	store, err := storeimpl.OpenJSONWithEvents(filepath.Join(dir, "store.json"), bus)
	if err != nil {
		t.Fatal(err)
	}
	l, err := rpc.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	sessions := new(centeroidc.MemorySessions)
	rpc.RegisterEvents(mux, bus)
	mux.Handle(statewire.Prefix, statewire.Routes(new(centeroidc.MemoryFlows), sessions))
	mux.Handle("/", rpc.Handler(store))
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
	ports := centerTestPorts(t)
	cert, keyPath := write("server.pem", "CERTIFICATE", serverDER), write("server-key.pem", "PRIVATE KEY", keyDER)
	caPath, caKeyPath := write("ca.pem", "CERTIFICATE", caDER), write("ca-key.pem", "PRIVATE KEY", caKeyDER)
	t.Setenv("ZEROLOOP_IMAGE_ARCHIVE", t.TempDir())
	cfg := config{ViewerOrigin: "https://viewer.example.test",
		CenterID: "local-center", StoreSocket: path,
		Web: listenerConfig{ports[0], cert, keyPath}, Executor: listenerConfig{ports[1], cert, keyPath},
		Enrollment: listenerConfig{ports[2], cert, keyPath}, Worker: listenerConfig{ports[3], cert, keyPath},
		ExecutorCA: caPath, ExecutorDomain: "edge.fixture",
		WebOrigin: "https://" + ports[0], OIDCIssuer: idp.URL, OIDCClientID: "fixture", OIDCSecretEnv: "ZEROLOOP_TEST_OIDC_SECRET",
		Admins: []struct {
			Issuer string `json:"issuer"`
			ID     string `json:"id"`
		}{{Issuer: idp.URL, ID: "user-a"}},
	}
	fixtureEnrollment(t, ctx, dir, &cfg, caPath, caKeyPath, store)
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
	if err := store.EnrollNode(ctx, storeprotocol.EnrollNodeRequest{
		Node:    centeridentity.Node{ID: "worker-a", Role: centeridentity.Worker},
		TLSHash: centeridentity.PublicKeyHash(workerLeaf), WorkerSignKey: workerPub, Actor: "operator",
	}); err != nil {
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
	inbox := make(chan storeprotocol.InboxDelivery, 1)
	worker := &centerworker.Client{Profiles: true,
		HTTP: workerHTTP, BaseURL: "https://" + cfg.Worker.Address, Post: func(_ context.Context, msg storeprotocol.InboxDelivery) error { inbox <- msg; return nil },
		Control: func(_ context.Context, ref protocol.AgentRef, action string) protocol.AgentSnapshot {
			state := protocol.AgentIdle
			if action == "stop" {
				state = protocol.AgentStopped
			}
			return protocol.AgentSnapshot{AgentStateChange: protocol.AgentStateChange{AgentRef: ref, State: state, Instance: "fixture", Sequence: 2}}
		},
		RequestCompact: func(_ context.Context, ref protocol.AgentRef) string {
			if ref.WorkspaceID != "ws1" || ref.AgentID != "agent" {
				t.Errorf("wrong agent: %+v", ref)
			}
			return "accepted"
		},
		InspectContext: func(_ context.Context, ws protocol.WorkspaceID, ids []protocol.AgentID) []protocol.AgentContext {
			if ws != "ws1" || len(ids) != 1 || ids[0] != "agent" {
				t.Errorf("context request: %q, %v", ws, ids)
			}
			return []protocol.AgentContext{
				{AgentID: "agent", InputTokens: 500, OutputTokens: 40, TotalTokens: 540, ContextWindow: 272000},
				{AgentID: "unrequested", TotalTokens: 99},
			}
		},
	}
	go func() {
		select {
		case <-startWorker:
		case <-ctx.Done():
			workerDone <- ctx.Err()
			return
		}
		workerDone <- worker.Run(ctx)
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
			req.Header.Set("Origin", cfg.WebOrigin)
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

	for cli, want := range map[*http.Client]string{ownerClient: "true", otherClient: "false"} {
		resp, err := cli.Get(cfg.WebOrigin + "/v1/session")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.Header.Get("X-Zeroloop-Admin") != want || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("wrong session metadata: %v", resp.Header)
		}
	}
	adminStatusURL := cfg.WebOrigin + "/v1/admin/status"
	doJSON(client, http.MethodGet, adminStatusURL, "", http.StatusUnauthorized)
	doJSON(otherClient, http.MethodGet, adminStatusURL, "", http.StatusForbidden)
	status := doJSON(ownerClient, http.MethodGet, adminStatusURL, "", http.StatusOK)
	if !bytes.Contains(status, []byte(`"center_id":"local-center"`)) || !bytes.Contains(status, []byte(`"event_bus"`)) || !bytes.Contains(status, []byte(`"store_rpc"`)) {
		t.Fatalf("missing runtime metrics: %s", status)
	}
	doJSON(client, http.MethodGet, cfg.WebOrigin+"/v1/admin/enrollment", "", http.StatusUnauthorized)
	doJSON(otherClient, http.MethodGet, cfg.WebOrigin+"/v1/admin/enrollment", "", http.StatusForbidden)
	doJSON(ownerClient, http.MethodGet, cfg.WebOrigin+"/v1/admin/enrollment", "", http.StatusServiceUnavailable)
	doJSON(otherClient, http.MethodPost, cfg.WebOrigin+"/v1/admin/enrollment/join/create", "", http.StatusForbidden)
	// A logged-in administrator still needs the same-origin header to mutate enrollment.
	doJSON(ownerClient, http.MethodPost, cfg.WebOrigin+"/v1/admin/enrollment/join/create", "", http.StatusForbidden)
	doJSON(ownerClient, http.MethodPost, cfg.WebOrigin+"/v1/admin/workers", `{"id":"worker-b"}`, http.StatusNotFound)

	doJSON(ownerClient, http.MethodPost, cfg.WebOrigin+"/v1/workspaces", `{"id":"ws1"}`, http.StatusOK)
	profiles := cfg.WebOrigin + "/v1/llm-profiles"
	save := func(cli *http.Client, model, key string) {
		data := doJSON(cli, http.MethodPut, profiles, fmt.Sprintf(`{"id":"mine","model":%q,"api_key":%q}`, model, key), http.StatusOK)
		if bytes.Contains(data, []byte(key)) || bytes.Contains(data, []byte("sealed")) || !bytes.Contains(data, []byte(model)) {
			t.Fatal("unexpected profile response")
		}
	}
	save(ownerClient, "gpt-6.3-astra", "fixture-alice-key")
	if bytes.Contains(doJSON(otherClient, http.MethodGet, profiles, "", 200), []byte("mine")) {
		t.Fatal("cross-tenant listing")
	}
	doJSON(otherClient, http.MethodPut, profiles, `{"id":"other","model":"unknown","api_key":"fixture"}`, 400)
	save(otherClient, "deepseek-v4.1-flash", "fixture-bob-key")
	doJSON(ownerClient, http.MethodPost, cfg.WebOrigin+"/v1/workspaces/ws1/agents", `{"id":"agent","name":"bot"}`, 400)
	doJSON(ownerClient, http.MethodPost, cfg.WebOrigin+"/v1/workspaces/ws1/agents", `{"id":"agent","name":"bot","llm_profile_id":"mine"}`, http.StatusOK)
	doJSON(otherClient, http.MethodPost, cfg.WebOrigin+"/v1/workspaces/ws1/agents", `{"id":"x","name":"x","llm_profile_id":"mine"}`, http.StatusNotFound)

	if _, err := store.RegisterExecutor(ctx, "operator", "exec-a", "exec-a"); err != nil {
		t.Fatal(err)
	}
	doJSON(otherClient, http.MethodPost, cfg.WebOrigin+"/v1/workspaces", `{"id":"ws2"}`, http.StatusOK)
	doJSON(otherClient, http.MethodPost, cfg.WebOrigin+"/v1/workspaces/ws2/agents", `{"id":"agent","name":"bot","llm_profile_id":"mine"}`, http.StatusOK)
	doJSON(ownerClient, http.MethodPost, cfg.WebOrigin+"/v1/workspaces", `{"id":"ws-auto"}`, http.StatusOK)
	auto := doJSON(ownerClient, http.MethodPost, cfg.WebOrigin+"/v1/workspaces/ws-auto/agents", `{"name":"auto","llm_profile_id":"mine"}`, http.StatusOK)
	if !bytes.Contains(auto, []byte(`"agent_id":"auto-`)) || !bytes.Contains(auto, []byte(`"name":"auto"`)) {
		t.Fatalf("generated agent id: %s", auto)
	}
	policyURL := cfg.WebOrigin + "/v1/admin/policy"
	accessURL := cfg.WebOrigin + "/v1/workspaces/ws2/agents/agent/executor-access"
	policy := fmt.Sprintf(`{"action":"create","delegation":{"user":{"Issuer":%q,"ID":"user-b"},"executor_id":"exec-a","operation":"shell"}}`, idp.URL)
	doJSON(otherClient, http.MethodGet, policyURL, "", http.StatusForbidden)
	doJSON(otherClient, http.MethodPost, policyURL+"/delegation", policy, http.StatusForbidden)
	doJSON(ownerClient, http.MethodPost, policyURL+"/delegation", policy, http.StatusOK)
	if raw := doJSON(ownerClient, http.MethodGet, policyURL, "", http.StatusOK); !bytes.Contains(raw, []byte(`"revision":1`)) {
		t.Fatalf("policy: %s", raw)
	}
	grant := `{"executor_id":"exec-a","operation":"shell","enabled":true,"expected":1}`
	doJSON(client, http.MethodGet, accessURL, "", http.StatusUnauthorized)
	doJSON(ownerClient, http.MethodGet, accessURL, "", http.StatusNotFound)
	doJSON(ownerClient, http.MethodPatch, accessURL, grant, http.StatusNotFound)
	doJSON(otherClient, http.MethodPatch, accessURL, `{"executor_id":"exec-a","operation":"task","enabled":true,"expected":1}`, http.StatusForbidden)
	if raw := doJSON(otherClient, http.MethodGet, accessURL, "", http.StatusOK); !bytes.Contains(raw, []byte(`"enabled":false`)) {
		t.Fatalf("delegation should be opt-in: %s", raw)
	}
	doJSON(otherClient, http.MethodPatch, accessURL, grant, http.StatusOK)
	if raw := doJSON(otherClient, http.MethodGet, accessURL, "", http.StatusOK); !bytes.Contains(raw, []byte(`"enabled":true`)) {
		t.Fatalf("owner change did not persist: %s", raw)
	}
	doJSON(otherClient, http.MethodPatch, accessURL, `{"executor_id":"exec-a","operation":"shell","enabled":false,"expected":1}`, http.StatusOK)

	direct := fmt.Sprintf(`{"action":"create","grant":{"request":{"User":{"Issuer":%q,"ID":"user-a"},"WorkspaceID":"ws1","AgentID":"agent","ExecutorID":"exec-a","Operation":"shell"},"user_allows":true,"agent_allows":true,"executor_allows":true}}`, idp.URL)
	doJSON(ownerClient, http.MethodPost, policyURL+"/grant", direct, http.StatusConflict)
	doJSON(ownerClient, http.MethodPost, policyURL+"/delegation", strings.Replace(policy, "user-b", "user-a", 1), http.StatusOK)
	doJSON(ownerClient, http.MethodPost, policyURL+"/delegation", strings.Replace(policy, `"action":"create"`, `"action":"delete","expected":1`, 1), http.StatusOK)
	if raw := doJSON(otherClient, http.MethodGet, accessURL, "", http.StatusOK); string(bytes.TrimSpace(raw)) != "[]" {
		t.Fatalf("deleted delegation still visible: %s", raw)
	}
	if raw := doJSON(ownerClient, http.MethodGet, policyURL, "", http.StatusOK); !bytes.Contains(raw, []byte(`"ID":"user-a"`)) {
		t.Fatalf("removing a delegation changed a different user's grant: %s", raw)
	}

	chatURL := cfg.WebOrigin + "/v1/workspaces/ws1/agents/agent/messages"
	eventsURL := cfg.WebOrigin + "/v1/workspaces/ws1/agents/agent/events"
	doJSON(client, http.MethodGet, eventsURL, "", http.StatusUnauthorized)
	doJSON(otherClient, http.MethodGet, eventsURL, "", http.StatusNotFound)
	doJSON(ownerClient, http.MethodGet, eventsURL+"?after=invalid", "", http.StatusBadRequest)
	if reset := doJSON(ownerClient, http.MethodGet, eventsURL+"?after=1:0", "", http.StatusOK); !bytes.Contains(reset, []byte("event: reset\n")) {
		t.Fatalf("stale cursor event: %s", reset)
	}
	eventCtx, stopEvents := context.WithCancel(ctx)
	defer stopEvents()
	eventReq, err := http.NewRequestWithContext(eventCtx, http.MethodGet, eventsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	// The event stream is bounded by its context rather than the request client.
	eventClient := *ownerClient
	eventClient.Timeout = 0
	events, err := eventClient.Do(eventReq)
	if err != nil {
		t.Fatal(err)
	}
	defer events.Body.Close()
	if events.StatusCode != http.StatusOK || events.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("chat event stream: %d %s", events.StatusCode, events.Header.Get("Content-Type"))
	}
	eventReader := bufio.NewReader(events.Body)
	readSSE := func(want string) (id, data string) {
		t.Helper()
		for {
			line, err := eventReader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if line == "\n" || strings.HasPrefix(line, ":") {
				continue
			}
			if strings.HasPrefix(line, "id: ") {
				id = strings.TrimSpace(strings.TrimPrefix(line, "id: "))
				continue
			}
			if line != "event: "+want+"\n" {
				t.Fatalf("SSE event = %q, want %q", line, want)
			}
			line, err = eventReader.ReadString('\n')
			if err != nil || !strings.HasPrefix(line, "data: ") {
				t.Fatalf("SSE payload = %q, %v", line, err)
			}
			return id, strings.TrimSpace(strings.TrimPrefix(line, "data: "))
		}
	}
	if id, data := readSSE("chat-page"); id != "0:0" || !strings.Contains(data, `"messages":[]`) {
		t.Fatalf("empty chat event %s %s", id, data)
	}
	if _, data := readSSE("tool-calls"); data != "[]" {
		t.Fatalf("empty tool event: %s", data)
	}

	doJSON(ownerClient, http.MethodPost, chatURL, `{"id":"event-1","text":"hello"}`, http.StatusBadRequest)
	upload, _ := json.Marshal(map[string]any{"id": "event-1", "ref": testChatRef(storeprotocol.ChatUser), "sealed": make([]byte, 48)})
	raw := doJSON(ownerClient, http.MethodPost, chatURL, string(upload), http.StatusAccepted)
	var queued storeprotocol.ChatMessage
	if json.Unmarshal(raw, &queued) != nil || queued.ID != "event-1" || queued.Delivery != "pending" || queued.WorkspaceSeq != 1 || queued.AgentSeq != 1 {
		t.Fatalf("receipt: %s", raw)
	}
	if id, data := readSSE("chat-page"); id != "1:0" || !strings.Contains(data, `"delivery":"pending"`) {
		t.Fatalf("pending chat event %s %s", id, data)
	}
	var page storeprotocol.ChatPage
	raw = doJSON(ownerClient, http.MethodGet, chatURL+"?after=latest", "", http.StatusOK)
	if json.Unmarshal(raw, &page) != nil || page.Next != 1 || len(page.Messages) != 1 || page.Messages[0].ID != queued.ID {
		t.Fatalf("initial page: %s", raw)
	}
	close(startWorker)
	select {
	case msg := <-inbox:
		if msg.Event.ID != "chat:"+queued.ID || !bytes.Contains(msg.Event.Payload, []byte(queued.Images.Digest)) || msg.WorkspaceSeq != 1 || msg.AgentSeq != 1 {
			t.Fatalf("worker inbox: %+v", msg)
		}
	case <-ctx.Done():
		t.Fatal("pending event was not delivered")
	}

	if id, data := readSSE("chat-page"); id != "1:1" || !strings.Contains(data, `"messages":[]`) {
		t.Fatalf("receipt-only chat event %s %s", id, data)
	}
	// Exercise encrypted replies larger than the ordinary tool request budget.
	replyBlob := make([]byte, 96<<10)
	replyRef := testChatRef(storeprotocol.ChatAssistant)
	replyRef.Digest = centerprotocol.ImageDigest(replyBlob)
	reply, _ := json.Marshal(map[string]any{"workspace_id": "ws1", "agent_id": "agent", "id": "user", "delivery_id": "1", "ref": replyRef, "sealed": replyBlob})
	checkBinding := func(key string) {
		raw := doJSON(workerHTTP, http.MethodPost, "https://"+cfg.Worker.Address+"/v1/llm-binding", `{"workspace_id":"ws1","agent_id":"agent"}`, 200)
		var b storeprotocol.ModelBinding
		if json.Unmarshal(raw, &b) != nil || b.Model != storeprotocol.AstraModel || b.APIKey != key {
			t.Error("wrong credential or model")
		}
	}
	checkBinding("fixture-alice-key")
	save(ownerClient, "gpt-6.3-astra", "fixture-rotated-key")
	checkBinding("fixture-rotated-key")
	if raw, err := os.ReadFile(filepath.Join(dir, "store.json")); err != nil || bytes.Contains(raw, []byte("fixture-rotated-key")) {
		t.Fatal("expected protected credential", err)
	}
	send, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+cfg.Worker.Address+"/v1/agent-tools/send_to",
		bytes.NewReader(reply))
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
	if id, data := readSSE("chat-page"); id != "2:1" || !strings.Contains(data, `"direction":"assistant"`) {
		t.Fatalf("assistant chat event %s %s", id, data)
	}
	raw = doJSON(ownerClient, http.MethodGet, chatURL, "", http.StatusOK)
	var msgs []storeprotocol.ChatMessage
	if json.Unmarshal(raw, &msgs) != nil || len(msgs) != 2 || msgs[0].Kind != storeprotocol.ChatUser ||
		msgs[1].Kind != storeprotocol.ChatAssistant || msgs[1].Text != "" || msgs[1].Images == nil {
		t.Fatalf("transcript: %s", raw)
	}
	doJSON(otherClient, http.MethodGet, cfg.WebOrigin+"/v1/workspaces/ws1/agents/agent/messages", "", http.StatusNotFound)
	doJSON(otherClient, http.MethodGet, chatURL+"?after=1", "", http.StatusNotFound)
	doJSON(ownerClient, http.MethodGet, chatURL+"?after=-1", "", http.StatusBadRequest)
	doJSON(ownerClient, http.MethodGet, chatURL+"?after=1&after=2", "", http.StatusBadRequest)
	before := doJSON(ownerClient, http.MethodGet, chatURL+"?before=1", "", http.StatusOK)
	var earlier storeprotocol.ChatPage
	if json.Unmarshal(before, &earlier) != nil || earlier.Next != 1 || len(earlier.Messages) != 1 || earlier.Messages[0].ID != msgs[0].ID {
		t.Fatal("earlier page")
	}
	doJSON(ownerClient, http.MethodGet, chatURL+"?before=-1", "", 400)
	doJSON(ownerClient, http.MethodGet, chatURL+"?at=unknown", "", 404)
	doJSON(otherClient, http.MethodGet, chatURL+"?at="+msgs[1].ID, "", 404)
	around := doJSON(ownerClient, http.MethodGet, chatURL+"?at="+msgs[1].ID, "", 200)
	if json.Unmarshal(around, &earlier) != nil || earlier.Next != 2 || len(earlier.Messages) != 2 {
		t.Fatal("anchor page")
	}
	raw = doJSON(ownerClient, http.MethodGet, chatURL+"?after=1", "", http.StatusOK)
	if json.Unmarshal(raw, &page) != nil || page.Next != 2 || len(page.Messages) != 1 || page.Messages[0].ID != msgs[1].ID {
		t.Fatalf("incremental reply: %s", raw)
	}
	raw = doJSON(ownerClient, http.MethodGet, chatURL+"?after=2", "", http.StatusOK)
	if json.Unmarshal(raw, &page) != nil || page.Next != 2 || page.Messages == nil || len(page.Messages) != 0 {
		t.Fatalf("unchanged transcript: %s", raw)
	}

	historyURL := cfg.WebOrigin + "/v1/workspaces/ws1/agents/agent/tool-calls"
	doJSON(otherClient, http.MethodGet, historyURL, "", http.StatusNotFound)
	doJSON(client, http.MethodGet, historyURL, "", http.StatusUnauthorized)
	if body := doJSON(ownerClient, http.MethodGet, historyURL, "", http.StatusOK); string(bytes.TrimSpace(body)) != "[]" {
		t.Fatalf("empty tool history: %s", body)
	}
	traceURL := "https://" + cfg.Worker.Address + "/v1/agent-tools/history"
	observedRunning := false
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
		if attempt.status == http.StatusOK && (attempt.state == "completed" || attempt.state == "running" && attempt.origin == queued.ID && !observedRunning) {
			if _, data := readSSE("tool-calls"); !strings.Contains(data, `"state":"`+attempt.state+`"`) {
				t.Fatalf("tool event: %s", data)
			}
			observedRunning = true
		}
	}
	var calls []storeprotocol.ToolCall
	raw = doJSON(ownerClient, http.MethodGet, historyURL, "", http.StatusOK)
	if json.Unmarshal(raw, &calls) != nil || len(calls) != 1 || calls[0].State != storeprotocol.ToolCompleted ||
		calls[0].Recipient != "user" || calls[0].FinishedAt.IsZero() {
		t.Fatalf("tool call history: %s", raw)
	}

	statusURL := cfg.WebOrigin + "/v1/agent-state"
	doJSON(client, http.MethodGet, statusURL, "", http.StatusUnauthorized)

	statusBody := func(state string) string {
		return fmt.Sprintf(`{"workspace_id":"ws1","agent_id":"agent","state":%q}`, state)
	}
	previewURL := cfg.WebOrigin + "/v1/workspaces/ws1/agents/agent/reply-stream"
	doJSON(otherClient, http.MethodGet, previewURL, "", http.StatusNotFound)
	doJSON(client, http.MethodGet, previewURL, "", http.StatusUnauthorized)
	doJSON(ownerClient, http.MethodGet, previewURL+"?attempt=test&offset=-1", "", http.StatusBadRequest)
	testPreviewTransport(t, ownerClient, worker, previewURL)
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
	for _, state := range []string{"invalid", "running", "thinking", "responding", "executing", "compacting", "idle", "stopped"} {
		if err := worker.PublishState(ctx, protocol.AgentStateChange{AgentRef: protocol.AgentRef{WorkspaceID: "ws1", AgentID: "agent"}, State: protocol.AgentState(state)}); err != nil {
			t.Fatal(err)
		}
		if state != "invalid" && state != "running" {
			readFrame("data: " + statusBody(state))
		}
	}

	failureURL := "https://" + cfg.Worker.Address + "/v1/agent-failure"
	failureNotice := `{"code":"model_rate_limit","workspace_id":"ws1","agent_id":"agent","notice_id":"ABCDEFGHIJKLMNOPQRSTUVWXYZ"}`
	doJSON(workerHTTP, http.MethodPost, failureURL, `{"workspace_id":"ws1","agent_id":"missing","notice_id":"ABCDEFGHIJKLMNOPQRSTUVWXYZ"}`, http.StatusNotFound)
	doJSON(workerHTTP, http.MethodPost, failureURL, failureNotice, http.StatusNoContent)
	if id, data := readSSE("chat-page"); id != "3:1" || !strings.Contains(data, `"kind":"system"`) {
		t.Fatalf("system chat event %s %s", id, data)
	}
	doJSON(workerHTTP, http.MethodPost, failureURL, failureNotice, http.StatusNoContent)
	raw = doJSON(ownerClient, http.MethodGet, chatURL, "", http.StatusOK)
	if json.Unmarshal(raw, &msgs) != nil || len(msgs) != 3 || msgs[2].Kind != storeprotocol.ChatSystem ||
		msgs[2].Text != failureMessage("model_rate_limit") || msgs[2].Author != nil || msgs[2].Delivery != "" || msgs[2].WorkspaceSeq != 0 {
		t.Fatalf("system notice transcript: %s", raw)
	}

	controlURL := cfg.WebOrigin + "/v1/workspaces/ws1/agents/agent/"
	for _, action := range []string{"status", "stop", "resume"} {
		method, body := http.MethodPost, "{}"
		if action == "status" {
			method, body = http.MethodGet, ""
		} else {
			doJSON(ownerClient, method, controlURL+action, "", http.StatusForbidden)
		}
		doJSON(client, method, controlURL+action, body, http.StatusUnauthorized)
		doJSON(otherClient, method, controlURL+action, body, http.StatusNotFound)
		var snap protocol.AgentSnapshot
		raw := doJSON(ownerClient, method, controlURL+action, body, http.StatusOK)
		if json.Unmarshal(raw, &snap) != nil || snap.AgentID != "agent" || snap.Instance != "fixture" || (action == "stop") != (snap.State == protocol.AgentStopped) {
			t.Fatalf("%s: %s", action, raw)
		}
	}
	statesURL := cfg.WebOrigin + "/v1/workspaces/ws1/agent-states"
	doJSON(otherClient, http.MethodGet, statesURL, "", http.StatusNotFound)
	var snapshots []protocol.AgentSnapshot
	if json.Unmarshal(doJSON(ownerClient, http.MethodGet, statesURL, "", http.StatusOK), &snapshots) != nil || len(snapshots) != 1 || snapshots[0].AgentID != "agent" {
		t.Fatalf("unexpected states %+v", snapshots)
	}
	compactURL := cfg.WebOrigin + "/v1/workspaces/ws1/agents/agent/compact"
	doJSON(client, http.MethodPost, compactURL, "{}", http.StatusUnauthorized)
	doJSON(otherClient, http.MethodPost, compactURL, "{}", http.StatusNotFound)
	doJSON(ownerClient, http.MethodPost, compactURL, "", http.StatusForbidden)
	doJSON(ownerClient, http.MethodPost, cfg.WebOrigin+"/v1/workspaces/ws1/agents/unknown/compact", "{}", http.StatusNotFound)
	if raw := doJSON(ownerClient, http.MethodPost, compactURL, "{}", http.StatusOK); !bytes.Contains(raw, []byte("accepted")) {
		t.Fatalf("compact response: %s", raw)
	}
	if raw := doJSON(ownerClient, http.MethodGet, chatURL, "", http.StatusOK); json.Unmarshal(raw, &msgs) != nil || len(msgs) != 3 {
		t.Fatal("command changed transcript")
	}
	contextURL := cfg.WebOrigin + "/v1/workspaces/ws1/context-usage"
	doJSON(client, http.MethodGet, contextURL, "", http.StatusUnauthorized)
	doJSON(otherClient, http.MethodGet, contextURL, "", http.StatusNotFound)
	raw = doJSON(ownerClient, http.MethodGet, contextURL, "", http.StatusOK)
	var usage []protocol.AgentContext
	if json.Unmarshal(raw, &usage) != nil || len(usage) != 1 || usage[0].AgentID != "agent" || usage[0].TotalTokens != 540 || usage[0].ContextWindow != 272000 {
		t.Fatalf("workspace context: %s", raw)
	}
	branchURL := cfg.WebOrigin + "/v1/workspaces/ws1/agents"
	branchBody := fmt.Sprintf(`{"id":"fork","name":"fork","llm_profile_id":"mine","branch":{"agent_id":"agent","message_id":%q}}`, msgs[1].ID)
	doJSON(otherClient, http.MethodPost, branchURL, branchBody, http.StatusNotFound)
	created := doJSON(ownerClient, http.MethodPost, branchURL, branchBody, http.StatusOK)
	var fork storeprotocol.Agent
	if json.Unmarshal(created, &fork) != nil || fork.ID != "fork" || fork.ProfileID != "mine" || fork.Branch == nil || fork.Branch.MessageID != msgs[1].ID {
		t.Fatal("branch binding")
	}
	inherited := doJSON(ownerClient, http.MethodGet, branchURL+"/fork/messages", "", http.StatusOK)
	var prefix []storeprotocol.ChatMessage
	if json.Unmarshal(inherited, &prefix) != nil || len(prefix) != 2 || prefix[1].AgentID != "agent" || prefix[1].ID != msgs[1].ID || prefix[0].Images == nil {
		t.Fatal("branch transcript")
	}

	templates := doJSON(ownerClient, http.MethodGet, profiles, "", 200)
	if !bytes.Contains(templates, []byte(`"templates"`)) || !bytes.Contains(templates, []byte("https://gpt.example/v1")) || bytes.Contains(templates, []byte("ca_file")) || bytes.Contains(templates, []byte(`"id":""`)) {
		t.Fatal("invalid templates")
	}
	ds := `{"id":"flash","model":"deepseek-flash","wire_api":"messages","base_url":"https://ds.example/anthropic","deepseek":{"max_tokens":2048,"temperature":0,"image_input":true,"stop_sequences":["stop"],"harness_headers":false},"api_key":"fixture-ds"}`
	doJSON(ownerClient, http.MethodPut, profiles, strings.Replace(ds, "messages", "responses", 1), 400)
	doJSON(ownerClient, http.MethodPut, profiles, strings.Replace(ds, "2048", "256001", 1), 400)
	doJSON(ownerClient, http.MethodPut, profiles, ds, 200)
	doJSON(ownerClient, http.MethodPut, profiles, strings.Replace(ds, "fixture-ds", "replacement-ds", 1), 200)
	doJSON(ownerClient, http.MethodPut, profiles, strings.Replace(ds, "2048", "2049", 1), 409)
	doJSON(ownerClient, http.MethodPost, cfg.WebOrigin+"/v1/workspaces/ws1/agents", `{"id":"flash","name":"flash","llm_profile_id":"flash"}`, 200)
	rawDS := doJSON(workerHTTP, http.MethodPost, "https://"+cfg.Worker.Address+"/v1/llm-binding", `{"workspace_id":"ws1","agent_id":"flash"}`, 200)
	var dsBinding storeprotocol.ModelBinding
	if json.Unmarshal(rawDS, &dsBinding) != nil || dsBinding.DeepSeek == nil || dsBinding.DeepSeek.Temperature == nil || *dsBinding.DeepSeek.Temperature != 0 || dsBinding.DeepSeek.MaxTokens != 2048 || dsBinding.APIKey != "replacement-ds" {
		t.Fatal("DeepSeek settings or key lost")
	}
	custom := `{"id":"proxy","model":"team/custom:latest","base_url":"https://proxy.example/v1/","wire_api":"responses","context_window":64000,"auto_compact_limit":48000,"reasoning_effort":"high","api_key":"fixture-proxy-key"}`
	// Replacing a key must preserve an existing public route even if its
	// endpoint is also in the current administrator catalog.
	public := strings.NewReplacer("proxy.example", "gpt.example", `"id":"proxy"`, `"id":"public"`).Replace(custom)
	for _, body := range []string{public, strings.Replace(public, "fixture-proxy-key", "replacement", 1)} {
		if bytes.Contains(doJSON(ownerClient, http.MethodPut, profiles, body, 200), []byte(`"preset":"gpt-6.3-astra"`)) {
			t.Fatal("unexpected change to public route")
		}
	}
	trusted := strings.Replace(custom, `"id":"proxy"`, `"id":"trusted","preset":"gpt-6.3-astra"`, 1)
	doJSON(ownerClient, http.MethodPut, profiles, trusted, 400)
	doJSON(ownerClient, http.MethodPut, profiles, strings.Replace(trusted, "proxy.example", "gpt.example", 1), 200)
	doJSON(ownerClient, http.MethodPut, profiles, strings.Replace(custom, "48000", "64000", 1), 400)
	profileList := doJSON(ownerClient, http.MethodPut, profiles, custom, 200)
	if bytes.Contains(profileList, []byte("fixture-proxy-key")) || !bytes.Contains(profileList, []byte("https://proxy.example/v1")) {
		t.Fatal("incorrect custom profile metadata")
	}
	doJSON(ownerClient, http.MethodPut, profiles, strings.Replace(custom, "proxy.example", "another.example", 1), 409)
	doJSON(ownerClient, http.MethodPut, profiles, strings.Replace(custom, "proxy.example", "127.0.0.1", 1), 400)
	doJSON(ownerClient, http.MethodPost, cfg.WebOrigin+"/v1/workspaces/ws1/agents", `{"id":"custom","name":"test","llm_profile_id":"proxy"}`, 200)
	resolved := doJSON(workerHTTP, http.MethodPost, "https://"+cfg.Worker.Address+"/v1/llm-binding", `{"workspace_id":"ws1","agent_id":"custom"}`, 200)
	var binding storeprotocol.ModelBinding
	if json.Unmarshal(resolved, &binding) != nil || binding.Model != "team/custom:latest" || binding.BaseURL != "https://proxy.example/v1" || binding.WireAPI != "responses" || binding.ContextWindow != 64000 || binding.AutoCompact != 48000 || binding.Effort != "high" || binding.APIKey != "fixture-proxy-key" {
		t.Fatal("wrong custom profile binding")
	}
	listed := doJSON(ownerClient, http.MethodGet, cfg.WebOrigin+"/v1/workspaces", "", http.StatusOK)
	if !bytes.Contains(listed, []byte(`"id":"ws1"`)) {
		t.Fatalf("list workspaces: %s", listed)
	}
	archiveURL := cfg.WebOrigin + "/v1/workspaces/ws1/agents/custom/archive"
	doJSON(otherClient, "POST", archiveURL, "{}", 404)
	doJSON(ownerClient, "POST", archiveURL, `{"lifecycle_version":7}`, 409)
	batchURL := cfg.WebOrigin + "/v1/agents/archive"
	doJSON(ownerClient, "POST", batchURL, `{"items":[]}`, 400)
	raw = doJSON(ownerClient, "POST", batchURL, `{"items":[{"workspace_id":"ws1","agent_id":"custom","lifecycle_version":0},{"workspace_id":"ws1","agent_id":"missing"}]}`, 200)
	if !bytes.Contains(raw, []byte(`"lifecycle":"archived"`)) || !bytes.Contains(raw, []byte(`"error":"not_found"`)) {
		t.Fatalf("batch: %s", raw)
	}
	searchURL := cfg.WebOrigin + "/v1/archived-agents?q=CUSTOM&limit=1"
	if !bytes.Contains(doJSON(ownerClient, "GET", searchURL, "", 200), []byte(`"total":1`)) || !bytes.Contains(doJSON(otherClient, "GET", searchURL, "", 200), []byte(`"total":0`)) {
		t.Fatal("archive search ownership")
	}
	doJSON(ownerClient, "POST", strings.TrimSuffix(archiveURL, "archive")+"resume", "{}", 404)
	agentURL := strings.TrimSuffix(archiveURL, "/archive")
	change := `{"name":"renamed","previous_name":"test","llm_profile_id":"flash","binding_version":0}`
	doJSON(ownerClient, "PATCH", agentURL, change, 409)
	doJSON(ownerClient, "DELETE", profiles+"/proxy", "{}", 409)
	doJSON(ownerClient, "POST", strings.TrimSuffix(archiveURL, "archive")+"unarchive", `{"lifecycle_version":1}`, 200)
	doJSON(otherClient, "PATCH", agentURL, strings.Replace(change, "flash", "mine", 1), 404)
	doJSON(otherClient, "DELETE", profiles+"/proxy", "{}", 404)
	doJSON(ownerClient, "PATCH", agentURL, "", 403)
	doJSON(ownerClient, "DELETE", profiles+"/proxy", "", 403)
	doJSON(ownerClient, "DELETE", profiles+"/proxy", "{}", 409)
	doJSON(ownerClient, "PATCH", agentURL, strings.Replace(change, "flash", "missing", 1), 404)
	doJSON(ownerClient, "PATCH", agentURL, strings.Replace(change, "{", `{"expected_endpoint":"https://stale.example/v1",`, 1), 409)
	saved := doJSON(ownerClient, "PATCH", agentURL, change, 200)
	var edited storeprotocol.Agent
	if json.Unmarshal(saved, &edited) != nil || edited.Model != dsBinding.Model || edited.Name != "renamed" || edited.ProfileID != "flash" || edited.BindingVersion != 1 || bytes.Contains(saved, []byte("api_key")) {
		t.Fatal("incorrect agent update")
	}
	doJSON(ownerClient, "PATCH", agentURL, change, 409)
	next := doJSON(workerHTTP, "POST", "https://"+cfg.Worker.Address+"/v1/llm-binding", `{"workspace_id":"ws1","agent_id":"custom"}`, 200)
	var rebound storeprotocol.ModelBinding
	if json.Unmarshal(next, &rebound) != nil || rebound.APIKey != dsBinding.APIKey || rebound.BindingVersion != 1 || rebound.WireAPI != "messages" {
		t.Fatal("worker still on original route")
	}
	result := doJSON(ownerClient, "DELETE", profiles+"/proxy", "{}", 200)
	if bytes.Contains(result, []byte(`"id":"proxy"`)) || bytes.Contains(result, []byte("api_key")) || bytes.Contains(result, []byte("replacement-ds")) {
		t.Fatal("invalid profile deletion response")
	}
	doJSON(ownerClient, "DELETE", profiles+"/proxy", "{}", 404)
	doJSON(ownerClient, "DELETE", profiles+"/flash", "{}", 409)
	// Exercise real browser and authenticated worker routes against the same store.
	tool := func(action, agent, source, target, delivery string, want int) []byte {
		t.Helper()
		body, _ := json.Marshal(map[string]string{"workspace_id": "ws1", "agent_id": agent, "id": target, "message": "inspect engine", "delivery_id": delivery})
		req, e := http.NewRequestWithContext(ctx, "POST", "https://"+cfg.Worker.Address+"/v1/agent-tools/"+action, bytes.NewReader(body))
		if e != nil {
			t.Fatal(e)
		}
		req.Header.Set("X-Zeroloop-Source-Event", source)
		res, e := workerHTTP.Do(req)
		if e != nil {
			t.Fatal(e)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(res.Body)
		if res.StatusCode != want {
			t.Fatalf("%s: %d %s", action, res.StatusCode, data)
		}
		return data
	}
	tool("spawn_agent", "agent", queued.ID, "review", "101", 409)
	tool("send_to", "agent", queued.ID, "flash", "102", 409)
	settings := `{"name":"bot","previous_name":"bot","llm_profile_id":"mine","binding_version":0,"child_profile_id":"flash"}`
	doJSON(otherClient, "PATCH", branchURL+"/agent", strings.Replace(settings, "flash", "mine", 1), 404)
	doJSON(ownerClient, "PATCH", branchURL+"/agent", settings, 200)
	bindingFor := func(agent string) storeprotocol.ModelBinding {
		body := fmt.Sprintf(`{"workspace_id":"ws1","agent_id":%q}`, agent)
		var b storeprotocol.ModelBinding
		if json.Unmarshal(doJSON(workerHTTP, "POST", "https://"+cfg.Worker.Address+"/v1/llm-binding", body, 200), &b) != nil {
			t.Fatal("binding")
		}
		return b
	}
	if b := bindingFor("agent"); !b.CanDelegate || b.SystemSkill == "" {
		t.Fatal("missing parent skill")
	}
	var child storeprotocol.Agent
	first := tool("spawn_agent", "agent", queued.ID, "review", "101", 200)
	if json.Unmarshal(first, &child) != nil || child.ParentID != "agent" || child.ProfileID != "flash" || !bytes.Equal(first, tool("spawn_agent", "agent", queued.ID, "review", "101", 200)) {
		t.Fatalf("incorrect spawn %s", first)
	}
	if b := bindingFor(child.ID); !b.CanMessageParent || b.CanDelegate || b.SystemSkill == "" || b.Model != dsBinding.Model {
		t.Fatal("bad child binding")
	}
	receive := func(agent string) string {
		t.Helper()
		select {
		case m := <-inbox:
			if m.AgentID != agent || m.Event.Kind != protocol.ExternalEvent || !bytes.Contains(m.Event.Payload, []byte("inspect engine")) {
				t.Fatalf("unexpected task %+v", m)
			}
			if strings.HasPrefix(m.Event.OriginID, "update:") != bytes.Contains(m.Event.Payload, []byte(`"stage":"update"`)) {
				t.Fatal("incorrect update marker")
			}
			return m.Event.OriginID
		case <-time.After(3 * time.Second):
			t.Fatal("missing task")
			return ""
		}
	}
	var catalog []struct {
		storeprotocol.Agent
		Skill *systemSkill `json:"system_skill"`
	}
	if err := json.Unmarshal(doJSON(ownerClient, "GET", branchURL, "", 200), &catalog); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, item := range catalog {
		if item.ID == child.ID {
			b := bindingFor(child.ID)
			found = item.Skill != nil && item.Skill.Text == b.SystemSkill && item.Skill.Changes != "" && b.SkillRelease == "implementation v3"
		}
	}
	if !found {
		t.Fatal("catalog differs from worker binding")
	}
	source := receive(child.ID)
	tool("spawn_agent", child.ID, source, "third", "201", 409)
	tool("send_to", child.ID, source, "agent", "202", 409)
	tool("send_to", "agent", queued.ID, "parent", "107", 409)
	update := tool("send_to", child.ID, source, "parent", "204", 200)
	if !bytes.Contains(update, []byte(`"id":"agent"`)) || !bytes.Equal(update, tool("send_to", child.ID, source, "parent", "204", 200)) {
		t.Fatal("invalid or duplicate update")
	}
	if id := receive("agent"); !strings.HasPrefix(id, "update:") {
		t.Fatal(id)
	}
	if result := tool("list_agents", "agent", queued.ID, "", "103", 200); !bytes.Contains(result, []byte(child.ID)) || bytes.Contains(result, []byte("api_key")) {
		t.Fatal("missing child")
	}
	tool("send_to", "agent", queued.ID, child.ID, "104", 200)
	source = receive(child.ID)
	tool("report_task", child.ID, source, "", "203", 200)
	tool("report_task", child.ID, source, "", "203", 200)
	receive("agent")
	directData, _ := json.Marshal(map[string]any{"id": "direct-supervision", "ref": testChatRef(storeprotocol.ChatUser), "sealed": make([]byte, 48)})
	doJSON(ownerClient, "POST", branchURL+"/"+child.ID+"/messages", string(directData), 202)
	select {
	case m := <-inbox:
		if m.Event.OriginID != "direct-supervision" {
			t.Fatal(m.Event.OriginID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing direct event")
	}
	tool("report_task", child.ID, "direct-supervision", "", "208", 400)
	tool("send_to", child.ID, "direct-supervision", "parent", "209", 200)
	receive("agent")
	for {
		id, _ := readSSE("chat-page")
		if id == "6:7" {
			break
		}
	}
	doJSON(ownerClient, "PATCH", branchURL+"/agent", `{"name":"bot","previous_name":"bot","llm_profile_id":"mine","binding_version":1,"child_profile_id":""}`, 200)
	tool("spawn_agent", "agent", queued.ID, "review", "105", 409)
	tool("send_to", "agent", queued.ID, child.ID, "106", 409)
	tool("send_to", child.ID, source, "parent", "205", 409)
	if b := bindingFor(child.ID); b.CanMessageParent || b.CanDelegate || b.SystemSkill == "" {
		t.Fatal("incorrect disabled child skill or tools")
	}
	if b := bindingFor("agent"); b.CanDelegate || b.SystemSkill != "" {
		t.Fatal("skill remained enabled")
	}
	if err := sessions.Revoke(ctx, sha256.Sum256([]byte(secret))); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AppendMessage(ctx, centerpolicy.Subject{Issuer: idp.URL, ID: "user-a"}, storeprotocol.ChatMessage{
		WorkspaceID: "ws1", AgentID: "agent", ID: "after-logout", Kind: storeprotocol.ChatAssistant, Images: testChatRef(storeprotocol.ChatAssistant),
	}); err != nil {
		t.Fatal(err)
	}
	if _, data := readSSE("session-ended"); data != "{}" {
		t.Fatalf("session ended: %s", data)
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

func testChatRef(kind centerprotocol.ChatKind) *centerprotocol.ImageRef {
	return &centerprotocol.ImageRef{Direction: kind, Format: centerprotocol.SealedMessageFormat, Version: "0123456789abcdef0123456789abcdef", Wrapped: "d3JhcHBlZA==", Digest: centerprotocol.ImageDigest(make([]byte, 48))}
}
