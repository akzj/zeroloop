package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/centersecret"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
	"github.com/akzj/zeroloop/internal/servicehttp"
)

func installedExecutor(ctx context.Context, args []string, log io.Writer) int {
	home, err := os.UserHomeDir()
	if err != nil || os.Geteuid() == 0 {
		fmt.Fprintln(log, "Run as a non-root user with a home directory")
		return 1
	}
	dir := filepath.Join(home, ".zeroloop-executor")
	if args[0] == "start" && os.Getenv("ZEROLOOP_SERVICE_LOG") == "1" {
		log = &rollingLog{path: filepath.Join(dir, "executor.log")}
		slog.SetDefault(slog.New(slog.NewJSONHandler(log, nil)).With("service", "executor"))
	}
	if args[0] == "join" && len(args) == 2 {
		client := &http.Client{Timeout: 10 * time.Second, CheckRedirect: servicehttp.NoRedirect}
		if ca := os.Getenv("CURL_CA_BUNDLE"); ca != "" {
			client, err = servicehttp.Client(10*time.Second, ca)
			if err != nil {
				fmt.Fprintln(log, err)
				return 1
			}
		}
		if err := joinExecutor(ctx, client, args[1], dir, log); err != nil {
			fmt.Fprintln(log, err)
			return 1
		}
	} else if args[0] != "start" || len(args) != 1 {
		fmt.Fprintln(log, "usage: zeroloop-executor join HTTPS_URL | start")
		return 2
	}
	path := func(name string) string { return filepath.Join(dir, name) }
	var cfg struct{ Center, Renew string }
	raw, err := os.ReadFile(path("connection.json"))
	if err != nil || json.Unmarshal(raw, &cfg) != nil {
		fmt.Fprintln(log, "missing installation configuration")
		return 1
	}
	fmt.Fprintln(log, "Starting in foreground. Restart with", path("zeroloop-executor"), "start")
	return run(ctx, []string{"-url", cfg.Center, "-cert", path("certificate.pem"), "-key", path("key.pem"), "-ca", path("center.pem"), "-worker-trust", path("workers.json"), "-binding-root", path("binding.pem"), "-hpke-key", path("current.key"), "-outbox", path("outbox"), "-renew-url", cfg.Renew, "-renew-ca", path("renewal.pem"), "-node-ca", path("nodes.pem"), "-shell-dir", path("work")}, log)
}

func joinExecutor(ctx context.Context, client *http.Client, endpoint, dir string, log io.Writer) error {
	u, err := url.Parse(endpoint)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || !regexp.MustCompile(`^/zeroloop/v1/[A-Z2-7]{26}$`).MatchString(u.EscapedPath()) {
		return errors.New("invalid join URL")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("installation directory must be private")
	}
	path := func(name string) string { return filepath.Join(dir, name) }
	if _, err := os.Lstat(path("certificate.pem")); !errors.Is(err, os.ErrNotExist) {
		return errors.New("refusing to replace existing identity")
	}
	key, err := enrollmentKey(path("key.pem"))
	if err != nil {
		return err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		return err
	}
	spki, err := x509.MarshalPKIXPublicKey(key.Public())
	if err != nil {
		return err
	}
	fmt.Fprintln(log, "Confirm this fingerprint in Center Admin → Executor enrollment:", enrollmentprotocol.JoinFingerprint(spki))
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	var bundle enrollmentprotocol.JoinBundle
	for {
		req, err := http.NewRequestWithContext(ctx, "POST", endpoint+"/join", bytes.NewReader(csr))
		if err != nil {
			return err
		}
		res, err := client.Do(req)
		if err != nil {
			return errors.New("registration connection failed; check HTTPS trust and retry")
		}
		if res.StatusCode == http.StatusOK {
			err = servicehttp.Decode(res.Body, 1<<20, &bundle)
			res.Body.Close()
			if err != nil {
				return err
			}
			break
		}
		res.Body.Close()
		if res.StatusCode != http.StatusAccepted {
			return fmt.Errorf("registration unavailable or expired (HTTP %d)", res.StatusCode)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
		}
	}
	cert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: bundle.Certificate})
	if _, err := tls.X509KeyPair(cert, pem.EncodeToMemory(keyPEM(key))); err != nil {
		return errors.New("issued certificate does not match local key")
	}
	leaf, err := x509.ParseCertificate(bundle.Certificate)
	roots := x509.NewCertPool()
	if err != nil || !roots.AppendCertsFromPEM(bundle.NodeCA) || len(leaf.URIs) != 1 || leaf.URIs[0].Scheme != "spiffe" || !strings.HasPrefix(leaf.URIs[0].Path, "/executor/") {
		return errors.New("invalid Executor identity")
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return err
	}
	if _, err := centersecret.LoadKey(path("current.key"), true); err != nil {
		return err
	}
	if len(bundle.Workers) == 0 {
		return errors.New("missing Worker trust")
	}
	cfg, _ := json.Marshal(map[string]string{"Center": bundle.Center, "Renew": "https://" + u.Host})
	files := map[string][]byte{"center.pem": bundle.CenterCA, "renewal.pem": bundle.RenewalCA, "nodes.pem": bundle.NodeCA, "binding.pem": bundle.BindingRoot, "connection.json": cfg}
	var workers []workerTrustConfig
	for id, pub := range bundle.Workers {
		if !centeridentity.ValidNodeID(id) {
			return errors.New("invalid Worker ID")
		}
		name := fmt.Sprintf("worker-%d.pem", len(workers))
		files[name] = pub
		workers = append(workers, workerTrustConfig{WorkerID: id, SignPublicKey: name})
	}
	files["workers.json"], _ = json.Marshal(map[string]any{"workers": workers})
	if err := os.MkdirAll(path("work"), 0700); err != nil {
		return err
	}
	// Roll back incomplete public configuration; keep node keys for a retry.
	var created []string
	committed := false
	defer func() {
		if !committed {
			for _, f := range created {
				_ = os.Remove(f)
			}
		}
	}()
	for name, body := range files {
		if err := createCredential(path(name), body); err != nil {
			return err
		}
		created = append(created, path(name))
	}
	if _, err := loadWorkerTrust(path("workers.json")); err != nil {
		return err
	}
	if err := createCredential(path("certificate.pem"), cert); err != nil {
		return err
	}
	committed = true
	return nil
}
