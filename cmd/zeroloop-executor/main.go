// zeroloop-executor connects to Center over the restricted Executor WSS protocol
// and runs operator-registered local tasks after Worker signature checks.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/akzj/zeroloop/internal/centerexecutor"
	"github.com/akzj/zeroloop/internal/centertask"
	"github.com/akzj/zeroloop/internal/remoteexec"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], os.Stderr))
}

func run(ctx context.Context, args []string, log io.Writer) int {
	flags := flag.NewFlagSet("zeroloop-executor", flag.ContinueOnError)
	flags.SetOutput(log)
	flags.Usage = func() {
		fmt.Fprintln(log, "usage: zeroloop-executor -url URL -cert FILE -key FILE -ca FILE -worker-pub FILE -config FILE")
	}
	base := flags.String("url", "", "Center Executor HTTPS origin")
	certFile := flags.String("cert", "", "Executor client certificate PEM")
	keyFile := flags.String("key", "", "Executor client key PEM")
	caFile := flags.String("ca", "", "Center server CA PEM")
	workerPub := flags.String("worker-pub", "", "trusted Worker Ed25519 public key PEM")
	config := flags.String("config", "", "operator-managed task registry")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *base == "" || *certFile == "" || *keyFile == "" || *caFile == "" || *workerPub == "" || *config == "" || flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	if err := connect(ctx, *base, *certFile, *keyFile, *caFile, *workerPub, *config, log); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(log, err)
		return 1
	}
	return 0
}

func connect(ctx context.Context, base, certFile, keyFile, caFile, workerPubPath, configPath string, log io.Writer) error {
	registry, err := remoteexec.Load(configPath)
	if err != nil {
		return err
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return err
	}
	pemBytes, err := os.ReadFile(caFile)
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pemBytes) {
		return errors.New("no Center CA certificates")
	}
	pub, err := loadWorkerPub(workerPubPath)
	if err != nil {
		return err
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{cert}}}
	defer tr.CloseIdleConnections()
	httpClient := &http.Client{Transport: tr}
	origin := strings.TrimRight(base, "/")
	httpsOrigin := origin
	switch {
	case strings.HasPrefix(origin, "https://"):
	case strings.HasPrefix(origin, "wss://"):
		httpsOrigin = "https://" + strings.TrimPrefix(origin, "wss://")
	default:
		return errors.New("Center Executor origin must be HTTPS or WSS")
	}
	client := &centerexecutor.Client{
		HTTP:    httpClient,
		BaseURL: origin,
		Verify: func(p centertask.Payload, sig []byte) error {
			return centertask.Verify(pub, p, sig, time.Now(), nil)
		},
		Launch: func(ctx context.Context, offer centerexecutor.Offer) (centertask.Payload, []byte, error) {
			return loadSignedOffer(ctx, httpClient, httpsOrigin, offer)
		},
		Execute: func(ctx context.Context, offer centerexecutor.Offer, p centertask.Payload) (int, string, error) {
			if p.TargetID == "" || p.Permission == "" {
				return 0, "", centertask.ErrInvalid
			}
			if p.JobID != offer.JobID || p.Permission != offer.ContentRef {
				return 0, "", centertask.ErrInvalid
			}
			res := registry.Run(ctx, offer.ContentRef)
			if res.Error != "" {
				return 1, "local-logs", errors.New(res.Error)
			}
			code := 1
			if res.ExitCode != nil {
				code = *res.ExitCode
			}
			return code, "local-logs", nil
		},
	}
	fmt.Fprintln(log, "zeroloop-executor connected")
	return client.Run(ctx)
}

func loadWorkerPub(path string) (ed25519.PublicKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("worker public key PEM required")
	}
	pub, err := x509.ParsePKIXPublicKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	ed, ok := pub.(ed25519.PublicKey)
	if !ok {
		return nil, errors.New("worker public key must be Ed25519")
	}
	return ed, nil
}

func loadSignedOffer(ctx context.Context, client *http.Client, httpsOrigin string, offer centerexecutor.Offer) (centertask.Payload, []byte, error) {
	if client == nil || httpsOrigin == "" || offer.JobID == "" {
		return centertask.Payload{}, nil, centertask.ErrInvalid
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, httpsOrigin+"/v1/jobs/"+offer.JobID+"/signed", nil)
	if err != nil {
		return centertask.Payload{}, nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return centertask.Payload{}, nil, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if err != nil {
		return centertask.Payload{}, nil, err
	}
	if res.StatusCode != http.StatusOK {
		return centertask.Payload{}, nil, fmt.Errorf("signed envelope %d", res.StatusCode)
	}
	env, err := centertask.UnmarshalEnvelope(raw)
	if err != nil {
		return centertask.Payload{}, nil, err
	}
	p := env.Payload()
	if p.JobID != offer.JobID || p.Permission != offer.ContentRef ||
		p.ContentHash != centertask.HashContent([]byte(offer.ContentRef)) {
		return centertask.Payload{}, nil, centertask.ErrInvalid
	}
	return p, append([]byte(nil), env.Signature...), nil
}
