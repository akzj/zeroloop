// zeroloop-worker connects to Center, runs Agent turns against a direct model
// HTTPS API, and optionally submits signed Executor jobs.
package main

import (
	"context"
	"crypto/ed25519"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerkeysvc"
	"github.com/akzj/zeroloop/internal/centerworker"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/internal/workeragent"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], os.Stderr))
}

func run(ctx context.Context, args []string, log io.Writer) int {
	if len(args) > 0 && args[0] == "redeem" {
		return runRedeem(ctx, args[1:], log)
	}
	flags := flag.NewFlagSet("zeroloop-worker", flag.ContinueOnError)
	flags.SetOutput(log)
	flags.Usage = func() {
		fmt.Fprintln(log, "usage: zeroloop-worker -url URL -cert FILE -key FILE -ca FILE -config FILE [-sign-key FILE -seal-master-env NAME -seal-recipient HEX] -state-dir DIR [-max-active N]")
		fmt.Fprintln(log, "       zeroloop-worker redeem -enroll-url URL -ca FILE -invite-id ID -token TOKEN -out-dir DIR")
	}
	base := flags.String("url", "", "Center Worker HTTPS origin")
	certFile := flags.String("cert", "", "Worker client certificate PEM")
	keyFile := flags.String("key", "", "Worker client key PEM")
	caFile := flags.String("ca", "", "Center server CA PEM")
	config := flags.String("config", "", "model configuration (Codex TOML or Worker JSON)")
	signKeyFile := flags.String("sign-key", "", "optional Ed25519 private key PEM for run_registered_task")
	sealMasterEnv := flags.String("seal-master-env", "", "env var holding seal master secret (>=32 bytes); required with -sign-key")
	sealRecipient := flags.String("seal-recipient", "", "32-byte recipient public key as hex; required with -sign-key")
	keySocket := flags.String("key-service-socket", "", "Key Service Unix socket for final job logs")
	stateDir := flags.String("state-dir", "", "required durable Agent directory")
	maxActive := flags.Int("max-active", 32, "maximum Agent runs in flight")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *base == "" || *certFile == "" || *keyFile == "" || *caFile == "" || *config == "" || *stateDir == "" || *maxActive < 1 || (*keySocket != "" && *signKeyFile == "") || flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	cfg, err := readConfig(*config)
	if err != nil {
		fmt.Fprintln(log, err)
		return 2
	}
	cfg.StateDir, cfg.MaxActive = *stateDir, *maxActive

	cert, err := tls.LoadX509KeyPair(*certFile, *keyFile)
	if err != nil {
		fmt.Fprintln(log, err)
		return 1
	}
	pemBytes, err := os.ReadFile(*caFile)
	if err != nil {
		fmt.Fprintln(log, err)
		return 1
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pemBytes) {
		fmt.Fprintln(log, "no Center CA certificates")
		return 1
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{cert},
	}}
	defer tr.CloseIdleConnections()
	httpClient := &http.Client{Transport: tr}
	centerBase := strings.TrimRight(*base, "/")
	httpOrigin := centerBase
	if strings.HasPrefix(centerBase, "wss://") {
		httpOrigin = "https://" + strings.TrimPrefix(centerBase, "wss://")
	}
	cfg.ToolHTTP, cfg.ToolBaseURL = httpClient, httpOrigin

	if *signKeyFile != "" {
		leaf, err := x509.ParseCertificate(cert.Certificate[0])
		if err != nil || len(leaf.URIs) != 1 || leaf.URIs[0].Scheme != "spiffe" {
			fmt.Fprintln(log, "Worker certificate requires a Worker node URI")
			return 1
		}
		workerID, ok := strings.CutPrefix(leaf.URIs[0].Path, "/worker/")
		if !ok || !centeridentity.ValidNodeID(workerID) {
			fmt.Fprintln(log, "Worker certificate requires a Worker node ID")
			return 1
		}
		if *sealMasterEnv == "" || *sealRecipient == "" {
			fmt.Fprintln(log, "-sign-key requires -seal-master-env and -seal-recipient")
			return 2
		}
		signKey, err := loadSignKey(*signKeyFile)
		if err != nil {
			fmt.Fprintln(log, err)
			return 1
		}
		master := []byte(os.Getenv(*sealMasterEnv))
		raw, err := hex.DecodeString(*sealRecipient)
		if err != nil || len(raw) != 32 || len(master) < 32 {
			fmt.Fprintln(log, "seal-master-env (>=32 bytes) and seal-recipient (32-byte hex) required")
			return 2
		}
		var recipient [32]byte
		copy(recipient[:], raw)
		cfg.Jobs = &workeragent.JobClient{
			WorkerID: workerID, HTTP: httpClient, BaseURL: httpOrigin, SignKey: signKey,
			SealMaster: master, SealRecipient: recipient,
		}
		if *keySocket != "" {
			keyClient, err := centerkeysvc.NewClient(*keySocket, os.Getenv("ZEROLOOP_KEY_SERVICE_TOKEN"))
			if err != nil {
				fmt.Fprintln(log, err)
				return 2
			}
			defer keyClient.Close()
			cfg.Jobs.KeyService = keyClient
		}

	}

	stateCtx, stopState := context.WithCancel(ctx)
	defer stopState()
	cfg.OnStateChange = observeAgentState(stateCtx, httpClient, httpOrigin)
	sess, err := workeragent.Open(ctx, cfg)
	if err != nil {
		fmt.Fprintln(log, err)
		return 1
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = sess.Close(closeCtx)
	}()

	client := &centerworker.Client{
		HTTP:           httpClient,
		BaseURL:        centerBase,
		Post:           sess.Post,
		InspectContext: sess.ContextUsage,
	}
	if err := client.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(log, err)
		return 1
	}
	return 0
}

func loadSignKey(path string) (ed25519.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, errors.New("sign-key PEM required")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, err
	}
	key, ok := parsed.(ed25519.PrivateKey)
	if !ok {
		return nil, errors.New("sign-key must be Ed25519")
	}
	return key, nil
}

const maxConfigBytes = 16 << 10

type configFile struct {
	BaseURL        string `json:"base_url"`
	Model          string `json:"model"`
	Provider       string `json:"provider"`
	APIKeyEnv      string `json:"api_key_env"`
	CAFile         string `json:"ca_file"`
	TimeoutSeconds int    `json:"timeout_seconds"`
}

func readConfig(path string) (workeragent.Config, error) {
	if filepath.Ext(path) == ".toml" {
		return readCodexConfig(path)
	}
	var cfg workeragent.Config
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxConfigBytes {
		return cfg, errors.New("Worker config must be a readable regular JSON file up to 16 KiB")
	}
	f, err := os.Open(path)
	if err != nil {
		return cfg, errors.New("could not open Worker config")
	}
	defer f.Close()
	c := configFile{Provider: "chat", TimeoutSeconds: 60}
	if servicehttp.Decode(f, maxConfigBytes, &c) != nil || c.BaseURL == "" || c.Model == "" {
		return cfg, errors.New("invalid Worker JSON config: base_url and model are required; only documented fields are allowed")
	}
	if c.TimeoutSeconds < 1 || c.TimeoutSeconds > 240 {
		return cfg, errors.New("Worker timeout_seconds must be between 1 and 240")
	}
	if c.CAFile != "" && !filepath.IsAbs(c.CAFile) {
		c.CAFile = filepath.Join(filepath.Dir(path), c.CAFile)
	}
	return workeragent.Config{
		BaseURL: c.BaseURL, Model: c.Model, Provider: c.Provider, APIKeyEnv: c.APIKeyEnv, CAFile: c.CAFile,
		Timeout: time.Duration(c.TimeoutSeconds) * time.Second,
	}, nil
}
