package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/akzj/zeroloop/internal/centerenroll"
)

func runRedeem(ctx context.Context, args []string, log io.Writer) int {
	flags := flag.NewFlagSet("zeroloop-worker redeem", flag.ContinueOnError)
	flags.SetOutput(log)
	flags.Usage = func() {
		fmt.Fprintln(log, "usage: zeroloop-worker redeem -enroll-url URL -ca FILE -invite-id ID -token TOKEN -out-dir DIR")
	}
	enrollURL := flags.String("enroll-url", "", "Center Enrollment HTTPS origin")
	caFile := flags.String("ca", "", "Enrollment / Center CA PEM")
	inviteID := flags.String("invite-id", "", "Worker invitation id")
	token := flags.String("token", "", "Worker invitation token")
	outDir := flags.String("out-dir", "", "directory for certificate.pem, key.pem, sign-key.pem")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *enrollURL == "" || *caFile == "" || *inviteID == "" || *outDir == "" || flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	if *token == "" {
		raw, err := io.ReadAll(io.LimitReader(os.Stdin, 256))
		*token = strings.TrimSpace(string(raw))
		clear(raw)
		if err != nil || *token == "" {
			fmt.Fprintln(log, "invitation token required on stdin")
			return 2
		}
	}
	if err := redeemWorker(ctx, redeemOpts{
		enrollURL: *enrollURL, caFile: *caFile, inviteID: *inviteID, token: *token, outDir: *outDir,
	}, log); err != nil {
		fmt.Fprintln(log, err)
		return 1
	}
	return 0
}

type redeemOpts struct {
	enrollURL, caFile, inviteID, token, outDir string
}

func redeemWorker(ctx context.Context, opts redeemOpts, log io.Writer) error {
	if !strings.HasPrefix(opts.enrollURL, "https://") {
		return errors.New("enroll-url must be https://")
	}
	pemBytes, err := os.ReadFile(opts.caFile)
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pemBytes) {
		return errors.New("no CA certificates")
	}
	tlsPub, tlsKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	signPub, signKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, tlsKey)
	if err != nil {
		return err
	}
	body, err := json.Marshal(map[string]any{
		"invitation_id": opts.inviteID, "token": opts.token,
		"csr_der": csrDER, "sign_public_key": []byte(signPub),
	})
	if err != nil {
		return err
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots}}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	url := strings.TrimRight(opts.enrollURL, "/") + centerenroll.WorkerRedemptionPath
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("redeem %d: %s", res.StatusCode, bytes.TrimSpace(raw))
	}
	var out struct {
		Certificate []byte `json:"certificate_der"`
	}
	if json.Unmarshal(raw, &out) != nil || len(out.Certificate) == 0 {
		return errors.New("invalid redeem response")
	}
	if _, err := x509.ParseCertificate(out.Certificate); err != nil {
		return errors.New("invalid certificate from enrollment")
	}
	if err := os.MkdirAll(opts.outDir, 0o700); err != nil {
		return err
	}
	tlsKeyDER, err := x509.MarshalPKCS8PrivateKey(tlsKey)
	if err != nil {
		return err
	}
	signKeyDER, err := x509.MarshalPKCS8PrivateKey(signKey)
	if err != nil {
		return err
	}
	writes := []struct {
		name  string
		block *pem.Block
	}{
		{"certificate.pem", &pem.Block{Type: "CERTIFICATE", Bytes: out.Certificate}},
		{"key.pem", &pem.Block{Type: "PRIVATE KEY", Bytes: tlsKeyDER}},
		{"sign-key.pem", &pem.Block{Type: "PRIVATE KEY", Bytes: signKeyDER}},
	}
	for _, w := range writes {
		path := filepath.Join(opts.outDir, w.name)
		if err := os.WriteFile(path, pem.EncodeToMemory(w.block), 0o600); err != nil {
			return err
		}
	}
	_ = tlsPub // bound via CSR
	fmt.Fprintln(log, "wrote", filepath.Join(opts.outDir, "certificate.pem"))
	fmt.Fprintln(log, "wrote", filepath.Join(opts.outDir, "key.pem"))
	fmt.Fprintln(log, "wrote", filepath.Join(opts.outDir, "sign-key.pem"))
	return nil
}
