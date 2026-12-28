package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/akzj/zeroloop/internal/centerenroll"
	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerpolicy"
	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
	"github.com/akzj/zeroloop/internal/store"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func TestJoinRequiresIndependentApproval(t *testing.T) {
	dir := t.TempDir()
	ctx := t.Context()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(48 * time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	write := func(name string, raw []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, raw, 0600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	certPath := write("ca.pem", pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	priv, _ := x509.MarshalPKCS8PrivateKey(key)
	keyPath := write("ca.key", pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: priv}))
	signer, roots, err := centerenroll.LoadLocalCA(certPath, keyPath, "edge.fixture")
	if err != nil {
		t.Fatal(err)
	}
	registry, err := centerenroll.OpenRegistry(filepath.Join(dir, "registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenJSON(filepath.Join(dir, "db.json"))
	if err != nil {
		t.Fatal(err)
	}
	issuer := centerenroll.Issuer{Enrollment: centerenroll.Service{Store: registry}, Signer: signer, Roots: roots, TrustDomain: "edge.fixture", Admit: func(ctx context.Context, id string) error {
		binding, actor, err := registry.CertificateBinding(ctx, id)
		if err != nil {
			return err
		}
		return db.EnrollNode(ctx, storeprotocol.EnrollNodeRequest{Node: centeridentity.Node{Role: binding.Route.Role, ID: binding.Route.ID}, Name: binding.Route.ExecutorName, TLSHash: binding.TLSHash, Actor: actor})
	}}
	cfg := config{CA: certPath, Join: &joinConfig{Origin: "https://join.fixture", Center: "https://center.fixture", CenterCA: certPath, RenewalCA: certPath, ReleaseBase: "https://release.fixture/v1", SHA256: map[string]string{"linux-amd64": strings.Repeat("a", 64)}, Workers: map[string]string{"worker": write("pub.pem", publicPEM(pub))}}}
	j, err := newJoin(cfg, issuer, pub)
	if err != nil {
		t.Fatal(err)
	}
	actor := centerpolicy.Subject{Issuer: "https://idp.fixture", ID: "operator"}
	cfg.Admins = []centerpolicy.Subject{actor}
	api := adminRoutes(cfg, nil, centerenroll.Service{}, nil, nil, j)
	create := func(user centerpolicy.Subject, want int) []byte {
		t.Helper()
		req := httptest.NewRequest("POST", "http://enrollment/join/create", strings.NewReader("name=build-host"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		data, _ := json.Marshal(user)
		req.Header.Set("X-ZeroLoop-Actor", base64.RawURLEncoding.EncodeToString(data))
		w := httptest.NewRecorder()
		api.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("join status %d, expected %d", w.Code, want)
		}
		return w.Body.Bytes()
	}
	create(centerpolicy.Subject{Issuer: "https://other.fixture", ID: actor.ID}, 403)
	var created struct {
		Created     string
		JoinEnabled bool
		Joins       []joinView
	}
	if err := json.Unmarshal(create(actor, 200), &created); err != nil || !created.JoinEnabled || len(created.Joins) != 1 || created.Created == "" || created.Joins[0].Command != "curl -fsSL https://join.fixture/zeroloop/v1/"+created.Created+"/install.sh | sh" {
		t.Fatal("missing installation command", err)
	}
	id := created.Created
	h := j.routes(http.NotFoundHandler())
	call := func(path string, body []byte, want int) []byte {
		t.Helper()
		method := "GET"
		if body != nil {
			method = "POST"
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, "https://join.fixture/zeroloop/v1/"+id+"/"+path, bytes.NewReader(body)))
		if w.Code != want {
			t.Fatalf("%s status=%d want %d", path, w.Code, want)
		}
		return w.Body.Bytes()
	}
	script := call("install.sh", nil, 200)
	if !bytes.Contains(script, []byte(id)) || bytes.Contains(script, []byte("PRIVATE KEY")) {
		t.Fatal("invalid installer")
	}
	cmd := exec.Command("sh", "-n")
	cmd.Stdin = bytes.NewReader(script)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	candidate := func() ([]byte, string) {
		pub, k, _ := ed25519.GenerateKey(rand.Reader)
		csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, k)
		if err != nil {
			t.Fatal(err)
		}
		spki, _ := x509.MarshalPKIXPublicKey(pub)
		return csr, enrollmentprotocol.JoinFingerprint(spki)
	}
	a, af := candidate()
	b, bf := candidate()
	call("join", []byte("bad"), 400)
	call("join", a, 202)
	call("join", b, 202)
	if len(j.views()[0].Fingerprints) != 2 {
		t.Fatal("missing candidate")
	}
	if page, _ := db.ExecutorDirectory(ctx, storeprotocol.LookupRequest{}); len(page.Items) != 0 {
		t.Fatal("registered before approval")
	}
	if err := j.approve(ctx, id, bf, "admin"); err != nil {
		t.Fatal(err)
	}
	if err := j.approve(ctx, id, af, "admin"); err == nil {
		t.Fatal("second approval")
	}
	call("join", a, 403)
	call("install.sh", nil, 404)
	var result enrollmentprotocol.JoinBundle
	if err := json.Unmarshal(call("join", b, 200), &result); err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(result.Certificate)
	if err != nil || enrollmentprotocol.JoinFingerprint(leaf.RawSubjectPublicKeyInfo) != bf {
		t.Fatal("wrong node certificate")
	}
	node := j.views()[0].Node
	session, err := db.Attach(ctx, node, "center")
	if err != nil {
		t.Fatal(err)
	}
	page, err := db.ExecutorDirectory(ctx, storeprotocol.LookupRequest{})
	if err != nil || len(page.Items) != 1 || !page.Items[0].Online {
		t.Fatalf("inventory %+v %v", page, err)
	}
	scope := storeprotocol.JobScope{User: centerpolicy.Subject{Issuer: "https://issuer.fixture", ID: "admin"}, WorkspaceID: "ws", AgentID: "agent"}
	if nodes, err := db.ExecutorsForAgent(ctx, scope); err != nil || len(nodes) != 0 {
		t.Fatal("implicit grant", err)
	}
	if err := db.Detach(ctx, session); err != nil {
		t.Fatal(err)
	}
	page, _ = db.ExecutorDirectory(ctx, storeprotocol.LookupRequest{})
	if page.Items[0].Online {
		t.Fatal("still online")
	}
	j.requests[id].Expires = time.Now().Add(-time.Second)
	call("join", b, 404)
}
