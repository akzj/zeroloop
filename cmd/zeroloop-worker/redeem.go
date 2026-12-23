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

	"github.com/akzj/zeroloop/internal/enrollmentprotocol"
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
	if err := os.MkdirAll(opts.outDir, 0700); err != nil {
		return err
	}
	certPath := filepath.Join(opts.outDir, "certificate.pem")
	if _, err := os.Lstat(certPath); !errors.Is(err, os.ErrNotExist) {
		return errors.New("enrollment certificate already exists or cannot be checked")
	}
	keyPath := filepath.Join(opts.outDir, "key.pem")
	signPath := filepath.Join(opts.outDir, "sign-key.pem")
	tlsKey, err := loadOrCreateRedeemKey(keyPath)
	if err != nil {
		return err
	}
	signKey, err := loadOrCreateRedeemKey(signPath)
	if err != nil {
		return err
	}
	csrDER, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, tlsKey)
	if err != nil {
		return err
	}
	body, err := json.Marshal(enrollmentprotocol.WorkerRedemptionRequest{
		InvitationID: opts.inviteID, Token: opts.token, CSR: csrDER, SignPublicKey: signKey.Public().(ed25519.PublicKey),
	})
	if err != nil {
		return err
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots}}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	url := strings.TrimRight(opts.enrollURL, "/") + enrollmentprotocol.WorkerRedemptionPath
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
	var out enrollmentprotocol.RedemptionResponse
	if json.Unmarshal(raw, &out) != nil || len(out.Certificate) == 0 {
		return errors.New("invalid redeem response")
	}
	cert, err := x509.ParseCertificate(out.Certificate)
	if err != nil || !tlsKey.Public().(ed25519.PublicKey).Equal(cert.PublicKey) {
		return errors.New("invalid certificate from enrollment")
	}
	if err := writeRedeemCredential(certPath, &pem.Block{Type: "CERTIFICATE", Bytes: out.Certificate}); err != nil {
		return err
	}
	for _, path := range []string{certPath, keyPath, signPath} {
		fmt.Fprintln(log, "wrote", path)
	}
	return nil
}

func loadOrCreateRedeemKey(path string) (ed25519.PrivateKey, error) {
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 4096 {
			return nil, errors.New("invalid Worker enrollment private key file")
		}
		return loadSignKey(path)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	defer clear(der)
	if err := writeRedeemCredential(path, &pem.Block{Type: "PRIVATE KEY", Bytes: der}); err != nil {
		return nil, err
	}
	return key, nil
}

func writeRedeemCredential(path string, block *pem.Block) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	err = errors.Join(pem.Encode(f, block), f.Sync(), f.Close())
	if err != nil {
		_ = os.Remove(path)
	}
	return err
}
