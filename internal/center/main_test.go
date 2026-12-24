package center

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/enrollmentprotocol"

	"github.com/akzj/zeroloop/internal/centerenroll"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centeroidc"
	"github.com/akzj/zeroloop/internal/centeroidc/statewire"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/edgeauth"
	storeimpl "github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/store/rpc"
	"github.com/akzj/zeroloop/internal/store/storetest"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/coder/websocket"
)

func TestDevelopmentHostSeparatesBrowserExecutorAndEnrollment(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires private Unix sockets")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("/tmp", "zl-center-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "store.sock")
	store, err := storeimpl.OpenJSON(filepath.Join(dir, "store.json"))
	if err != nil {
		t.Fatal(err)
	}
	l, err := rpc.Listen(path)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle(statewire.Prefix, statewire.Routes(new(centeroidc.MemoryFlows), new(centeroidc.MemorySessions)))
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
		_ = json.NewEncoder(w).Encode(map[string]any{"issuer": issuer, "authorization_endpoint": issuer + "/auth", "token_endpoint": issuer + "/token", "jwks_uri": issuer + "/jwks"})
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
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, caPub, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, err = x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}
	makeCert := func(template x509.Certificate) ([]byte, ed25519.PrivateKey) {
		t.Helper()
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		template.NotBefore = now.Add(-time.Minute)
		template.NotAfter = now.Add(time.Minute)
		template.KeyUsage = x509.KeyUsageDigitalSignature
		der, err := x509.CreateCertificate(rand.Reader, &template, ca, pub, caKey)
		if err != nil {
			t.Fatal(err)
		}
		return der, key
	}
	serverDER, serverKey := makeCert(x509.Certificate{SerialNumber: big.NewInt(2), IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	keyDER, err := x509.MarshalPKCS8PrivateKey(serverKey)
	if err != nil {
		t.Fatal(err)
	}
	caKeyDER, err := x509.MarshalPKCS8PrivateKey(caKey)
	if err != nil {
		t.Fatal(err)
	}
	ports := centerTestPorts(t)
	a, b, e, w := ports[0], ports[1], ports[2], ports[3]
	cert, key := write("server.pem", "CERTIFICATE", serverDER), write("server-key.pem", "PRIVATE KEY", keyDER)
	caPath, caKeyPath := write("ca.pem", "CERTIFICATE", caDER), write("ca-key.pem", "PRIVATE KEY", caKeyDER)
	cfg := config{
		CenterID: "local-center", StoreSocket: path,
		Web: listenerConfig{a, cert, key}, Executor: listenerConfig{b, cert, key}, Enrollment: listenerConfig{e, cert, key},
		Worker:     listenerConfig{w, cert, key},
		ExecutorCA: caPath, ExecutorDomain: "edge.fixture",
		WebOrigin: "https://" + a, OIDCIssuer: idp.URL, OIDCClientID: "fixture", OIDCSecretEnv: "ZEROLOOP_TEST_OIDC_SECRET",
	}
	enrollment := fixtureEnrollment(t, ctx, dir, &cfg, caPath, caKeyPath, store)
	t.Setenv(cfg.OIDCSecretEnv, "fixture-only")
	bad := cfg
	bad.Web.Address = "0.0.0.0:10099"
	bad.WebOrigin = "https://" + bad.Web.Address
	if err := validate(bad); err == nil {
		t.Fatal("public bind accepted")
	}
	private := cfg
	private.Web.Address = "10.0.0.20:10099"
	private.WebOrigin = "https://" + private.Web.Address
	if err := validate(private); err != nil {
		t.Fatalf("private Web bind rejected: %v", err)
	}
	private.Worker.Address = "10.0.0.20:10100"
	if err := validate(private); err == nil {
		t.Fatal("non-loopback Worker bind accepted")
	}
	overlap := cfg
	overlap.Enrollment.Address = overlap.Web.Address
	if err := validate(overlap); err == nil {
		t.Fatal("overlapping listeners accepted")
	}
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
	client := &http.Client{Transport: tr, Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for {
		res, err := client.Get(cfg.WebOrigin + "/auth/login")
		if err == nil {
			res.Body.Close()
			if res.StatusCode != http.StatusSeeOther || !strings.HasPrefix(res.Header.Get("Location"), idp.URL+"/auth?") {
				t.Fatalf("unexpected login route: %s %v", res.Status, res.Header)
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal(err)
		case <-time.After(15 * time.Millisecond):
		}
	}
	get := func(h *http.Client, url string, want int) {
		t.Helper()
		res, err := h.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("%s -> %d", url, res.StatusCode)
		}
	}
	get(client, cfg.WebOrigin+"/v1/executor", 404)
	get(client, cfg.WebOrigin+"/v1/worker", 404)
	get(client, cfg.WebOrigin+enrollmentprotocol.RedemptionPath, 404)
	get(client, "https://"+e+"/auth/login", 404)
	get(client, "https://"+e+"/v1/executor", 404)
	if res, err := client.Get("https://" + w + "/auth/login"); err == nil {
		res.Body.Close()
		t.Fatal("certificate-free access on worker listener accepted")
	}
	// Unauthenticated product UI redirects to OIDC login; deep links do too.
	resHome, err := client.Get(cfg.WebOrigin + "/")
	if err != nil {
		t.Fatal(err)
	}
	resHome.Body.Close()
	if resHome.StatusCode != http.StatusSeeOther || resHome.Header.Get("Location") != "/auth/login" {
		t.Fatalf("unauthenticated /: %s loc=%q", resHome.Status, resHome.Header.Get("Location"))
	}
	resApp, err := client.Get(cfg.WebOrigin + "/app/workspaces")
	if err != nil {
		t.Fatal(err)
	}
	resApp.Body.Close()
	if resApp.StatusCode != http.StatusSeeOther || resApp.Header.Get("Location") != "/auth/login" {
		t.Fatalf("unauthenticated deep link: %s loc=%q", resApp.Status, resApp.Header.Get("Location"))
	}
	if res, err := client.Get("https://" + b + "/auth/login"); err == nil {
		res.Body.Close()
		t.Fatal("certificate-free public access accepted")
	}
	if res, err := client.Get("https://" + b + enrollmentprotocol.RedemptionPath); err == nil {
		res.Body.Close()
		t.Fatal("certificate-free enrollment on executor listener accepted")
	}

	// Enrollment redemption is reachable only on the enrollment listener.
	creds, err := centerenroll.Service{Store: enrollment}.Create(ctx, "operator", storeprotocol.InvitationSpec{ExecutorID: "node-a", Name: "node-a", ExpiresAt: now.Add(time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	nodePub, nodeKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, nodeKey)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{"invitation_id": creds.ID, "token": creds.Token, "csr_der": csr})
	if err != nil {
		t.Fatal(err)
	}
	redeem := func(base string, want int) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+enrollmentprotocol.RedemptionPath, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		data, _ := io.ReadAll(io.LimitReader(res.Body, 16<<10))
		if res.StatusCode != want {
			t.Fatalf("%s redeem -> %d (%s)", base, res.StatusCode, data)
		}
		return data
	}
	redeem(cfg.WebOrigin, 404)
	if res, err := client.Post("https://"+b+enrollmentprotocol.RedemptionPath, "application/json", bytes.NewReader(body)); err == nil {
		res.Body.Close()
		t.Fatal("certificate-free redeem on executor listener accepted")
	}
	raw := redeem("https://"+e, 200)
	var issued struct {
		Certificate []byte `json:"certificate_der"`
	}
	if json.Unmarshal(raw, &issued) != nil || len(issued.Certificate) == 0 {
		t.Fatalf("certificate missing: %s", raw)
	}
	if _, err := x509.ParseCertificate(issued.Certificate); err != nil {
		t.Fatal(err)
	}
	_ = nodePub

	request := centerpolicy.Request{User: centerpolicy.Subject{Issuer: idp.URL, ID: "test-user"}, WorkspaceID: "ws1", AgentID: "agent", ExecutorID: "node-a", Operation: "diagnose"}
	if _, err := store.ChangePolicyGrant(ctx, storeprotocol.PolicyGrantChange{Action: storeprotocol.PolicyCreate, Grant: storeprotocol.Grant{Request: request, UserAllows: true, AgentAllows: true, ExecutorAllows: true}}); err != nil {
		t.Fatal(err)
	}
	nodeTr := tr.Clone()
	nodeTr.TLSClientConfig.Certificates = []tls.Certificate{{Certificate: [][]byte{issued.Certificate}, PrivateKey: nodeKey}}
	defer nodeTr.CloseIdleConnections()
	nodeClient := &http.Client{Transport: nodeTr, Timeout: time.Second}
	get(nodeClient, "https://"+b+"/auth/login", 404)
	get(nodeClient, "https://"+b+enrollmentprotocol.RedemptionPath, 404)
	get(nodeClient, "https://"+b+"/v1/jobs/job/signed", 404)
	get(nodeClient, "https://"+b+"/v1/jobs/job/sealed", 404)
	recipient, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var challenge edgeauth.Challenge
	origin := "https://" + b
	if err := edgeauth.Call(ctx, nodeClient, origin+edgeauth.ChallengePath, map[string]string{"operation": edgeauth.Bind}, &challenge); err != nil {
		t.Fatal(err)
	}
	signed, err := edgeauth.SignRequest(nodeTr.TLSClientConfig.Certificates[0], edgeauth.Bind, challenge, recipient.PublicKey().Bytes())
	if err != nil {
		t.Fatal(err)
	}
	modified := signed
	modified.Payload = []byte(`"changed after signing"`)
	if err := edgeauth.Call(ctx, nodeClient, origin+edgeauth.BindPath, modified, &struct{}{}); err == nil {
		t.Fatal("accepted modified key registration")
	}
	if err := edgeauth.Call(ctx, nodeClient, origin+edgeauth.BindPath, signed, &struct{}{}); err != nil {
		t.Fatal(err)
	}
	if err := edgeauth.Call(ctx, nodeClient, origin+edgeauth.BindPath, signed, &struct{}{}); err == nil {
		t.Fatal("accepted replayed key registration")
	}
	legacy, _, err := websocket.Dial(ctx, "wss://"+b+centerprotocol.ExecutorPath, &websocket.DialOptions{
		HTTPClient: nodeClient, Subprotocols: []string{"zeroloop.executor.v3"},
	})
	if err == nil {
		_, _, err = legacy.Read(ctx)
		_ = legacy.CloseNow()
		if websocket.CloseStatus(err) != websocket.StatusProtocolError {
			t.Fatalf("old Executor protocol was not rejected: %v", err)
		}
	}
	conn, _, err := websocket.Dial(ctx, "wss://"+b+"/v1/executor", &websocket.DialOptions{HTTPClient: nodeClient, Subprotocols: []string{centerprotocol.ExecutorSubprotocol}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"ready"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RegisterWorker(ctx, "worker-a", [32]byte{1}); err != nil {
		t.Fatal(err)
	}
	seedJobOrigin(ctx, t, store, request.User)
	job := storetest.Submission(storeprotocol.JobSpec{ID: "job", ExecutorID: "node-a", ContentRef: "opaque", Authorization: request, WorkerID: "worker-a"})
	if _, err := store.SubmitSealedJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	_, payload, err := conn.Read(ctx)
	if err != nil || !strings.Contains(string(payload), `"content_ref":"opaque"`) {
		t.Fatalf("opaque offer missing: %s %v", payload, err)
	}
	var offer struct {
		JobID      string `json:"job_id"`
		DispatchID string `json:"dispatch_id"`
	}
	if json.Unmarshal(payload, &offer) != nil || offer.JobID == "" {
		t.Fatalf("offer decode: %s", payload)
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"received","job_id":"`+offer.JobID+`","dispatch_id":"`+offer.DispatchID+`"}`)); err != nil {
		t.Fatal(err)
	}
	_ = conn.CloseNow()
	conn, _, err = websocket.Dial(ctx, "wss://"+b+"/v1/executor", &websocket.DialOptions{HTTPClient: nodeClient, Subprotocols: []string{centerprotocol.ExecutorSubprotocol}})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	result := []byte(`{"type":"result","job_id":"` + offer.JobID + `","dispatch_id":"` + offer.DispatchID + `","result":{"exit_code":0}}`)
	for range 2 {
		if err := conn.Write(ctx, websocket.MessageText, result); err != nil {
			t.Fatal(err)
		}
		_, ack, err := conn.Read(ctx)
		if err != nil || !strings.Contains(string(ack), `"type":"result_ack"`) {
			t.Fatalf("recovered result acknowledgment: %s %v", ack, err)
		}
	}
	if err := conn.Write(ctx, websocket.MessageText, []byte(`{"type":"ready"}`)); err != nil {
		t.Fatal(err)
	}
	if completed, err := store.Job(ctx, offer.JobID); err != nil || completed.State != storeprotocol.Finished {
		t.Fatalf("recovered job was not finished: %+v %v", completed, err)
	}
	if err := store.RevokeNode(ctx, storeprotocol.RevokeNodeRequest{
		Node: centeridentity.Node{Role: centeridentity.Executor, ID: "node-a"}, Actor: "operator",
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := conn.Read(ctx); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("node not closed after revoke: %v", err)
	}
}

func centerTestPorts(t *testing.T) [4]string {
	t.Helper()
	var ports [4]string
	for i := range ports {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		defer listener.Close()
		ports[i] = listener.Addr().String()
	}
	return ports
}
