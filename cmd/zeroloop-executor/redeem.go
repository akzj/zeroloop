package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/akzj/zeroloop/internal/enrollmentprotocol"

	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/jsonfile"
)

func executorRedeem(ctx context.Context, args []string, log io.Writer) int {
	flags := flag.NewFlagSet("redeem", flag.ContinueOnError)
	flags.SetOutput(log)
	origin := flags.String("enroll-url", "", "Center enrollment passthrough HTTPS origin")
	ca := flags.String("ca", "", "trusted enrollment server CA PEM")
	id := flags.String("invite-id", "", "invitation identifier")
	dir := flags.String("out-dir", "", "private local credential directory")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *origin == "" || *ca == "" || *id == "" || *dir == "" || flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	token, err := io.ReadAll(io.LimitReader(os.Stdin, 256))
	if err == nil {
		err = redeemExecutor(ctx, *origin, *ca, *id, strings.TrimSpace(string(token)), *dir)
	}
	clear(token)
	if err != nil {
		fmt.Fprintln(log, err)
		return 1
	}
	return 0
}

func redeemExecutor(ctx context.Context, origin, ca, id, token, dir string) error {
	u, err := url.Parse(origin)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") || token == "" {
		return errors.New("an HTTPS enrollment origin and token on stdin are required")
	}
	raw, err := os.ReadFile(ca)
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(raw) {
		return errors.New("invalid enrollment server CA")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	certPath, keyPath := filepath.Join(dir, "certificate.pem"), filepath.Join(dir, "key.pem")
	if _, err := os.Stat(certPath); !errors.Is(err, os.ErrNotExist) {
		return errors.New("enrollment certificate already exists or cannot be checked")
	}
	key, err := enrollmentKey(keyPath)
	if err != nil {
		return err
	}
	csr, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		return err
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots}}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var result enrollmentprotocol.RedemptionResponse
	err = edgeauth.Call(ctx, client, strings.TrimRight(origin, "/")+enrollmentprotocol.RedemptionPath, enrollmentprotocol.RedemptionRequest{
		InvitationID: id, Token: token, CSR: csr,
	}, &result)
	if err != nil {
		return err
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: result.Certificate})
	if _, err := tls.X509KeyPair(certPEM, pem.EncodeToMemory(keyPEM(key))); err != nil {
		return errors.New("invalid certificate from enrollment")
	}
	return createCredential(certPath, certPEM)
}

func enrollmentKey(path string) (ed25519.PrivateKey, error) {
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 4096 {
			return nil, errors.New("invalid Executor TLS private key file")
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		defer clear(raw)
		p, _ := pem.Decode(raw)
		if p == nil {
			return nil, errors.New("invalid Executor TLS private key")
		}
		defer clear(p.Bytes)
		value, err := x509.ParsePKCS8PrivateKey(p.Bytes)
		key, ok := value.(ed25519.PrivateKey)
		if err != nil || !ok {
			return nil, errors.New("Executor TLS private key must use Ed25519")
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	if err := createCredential(path, pem.EncodeToMemory(keyPEM(key))); err != nil {
		return nil, err
	}
	return key, nil
}

func keyPEM(key ed25519.PrivateKey) *pem.Block {
	der, _ := x509.MarshalPKCS8PrivateKey(key)
	return &pem.Block{Type: "PRIVATE KEY", Bytes: der}
}

func createCredential(path string, contents []byte) error {
	f, err := os.OpenFile(path, os.O_EXCL|os.O_WRONLY|os.O_CREATE, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(contents)
	err = errors.Join(err, f.Sync(), f.Close())
	if err != nil {
		_ = os.Remove(path)
		return err
	}
	return jsonfile.SyncDir(filepath.Dir(path))
}
