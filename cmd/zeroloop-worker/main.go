// zeroloop-worker connects to Center, runs Agent turns against a direct model
// HTTPS API, and optionally submits signed Executor jobs.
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
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/keyservice"
	"github.com/akzj/zeroloop/internal/llmcatalog"
	"github.com/akzj/zeroloop/internal/noderenewal"
	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/internal/storeclient"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/internal/telemetry"
	"github.com/akzj/zeroloop/internal/workeragent"
	"github.com/akzj/zeroloop/internal/workeragent/centerworker"
)

func main() {
	telemetry.Configure("worker")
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
		fmt.Fprintln(log, "usage: zeroloop-worker -url URL -cert FILE -key FILE -ca FILE [-config FILE] -state-dir DIR [-renew-url URL -renew-ca FILE -node-ca FILE] [-key-service-socket FILE | -key-service-network-config FILE] [-sign-key FILE -binding-root FILE] [-dev | -migrate-workspace-state] [-max-active N] [-store-network-config FILE]")
		fmt.Fprintln(log, "       zeroloop-worker redeem -enroll-url URL -ca FILE -invite-id ID -token TOKEN -out-dir DIR")
	}
	base := flags.String("url", "", "Center Worker HTTPS origin")
	certFile := flags.String("cert", "", "Worker client certificate PEM")
	keyFile := flags.String("key", "", "Worker client key PEM")
	caFile := flags.String("ca", "", "Center server CA PEM")
	var renewalOpts noderenewal.Options
	renewalOpts.Flags(flags)
	config := flags.String("config", "", "legacy model configuration (required without ZEROLOOP_LLM_CATALOG)")
	signKeyFile := flags.String("sign-key", "", "optional Ed25519 private key PEM for Shell job submission")
	bindingRoot := flags.String("binding-root", "", "trusted HPKE binding signer public key PEM")
	keySocket := flags.String("key-service-socket", "", "Key Service Unix socket for Workspace keys and tasks")
	keyNetwork := flags.String("key-service-network-config", "", "Key Service mTLS client configuration")
	storeNetwork := flags.String("store-network-config", "", "optional Store mTLS configuration for Executor discovery")
	stateDir := flags.String("state-dir", "", "required durable Agent directory")
	dev := flags.Bool("dev", false, "store plaintext Agent state and compact snapshots, allow private HTTPS model proxies")
	migrate := flags.Bool("migrate-workspace-state", false, "convert stopped Worker plaintext state in place")
	maxActive := flags.Int("max-active", 32, "maximum Agent runs in flight")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if !renewalOpts.Valid() {
		fmt.Fprintln(log, "-renew-url, -renew-ca and -node-ca must be configured together")
		return 2
	}
	hasKeyService := *keySocket != "" || *keyNetwork != ""
	if *base == "" || *certFile == "" || *keyFile == "" || *caFile == "" || (*config == "" && os.Getenv("ZEROLOOP_LLM_CATALOG") == "") || *stateDir == "" || *maxActive < 1 || ((!*dev || *signKeyFile != "") && !hasKeyService) || (*dev && *migrate) || (*keySocket != "" && *keyNetwork != "") || (*storeNetwork != "" && *signKeyFile == "") || flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	catalog, err := llmcatalog.Load(os.Getenv("ZEROLOOP_LLM_CATALOG"))
	if err != nil {
		fmt.Fprintln(log, err)
		return 2
	}
	cfg := workeragent.Config{IntentEnabled: true}
	if *config != "" {
		cfg, err = readConfig(*config)
	}
	cfg.Catalog, cfg.RouteProfiles = catalog, true
	if err != nil {
		fmt.Fprintln(log, err)
		return 2
	}
	slog.Info("worker.model_timeouts", "idle_ms", cfg.IdleTimeout.Milliseconds(), "total_ms", cfg.Timeout.Milliseconds())
	cfg.StateDir, cfg.MaxActive = *stateDir, *maxActive
	cfg.DevCompactDumps = *dev
	cfg.ModelNetwork, err = workeragent.NewModelNetworkPolicy(*dev, os.Getenv("ZEROLOOP_LLM_TRUSTED_BASE_URLS"))
	if err != nil {
		fmt.Fprintln(log, err)
		return 2
	}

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
	var renewal *noderenewal.Manager
	if renewalOpts.Enabled() {
		renewal, err = noderenewal.New(renewalOpts, centeridentity.Worker, *certFile, cert)
		if err != nil {
			fmt.Fprintln(log, err)
			return 1
		}
		tr.TLSClientConfig.Certificates = nil
		tr.TLSClientConfig.GetClientCertificate = renewal.ClientCertificate
	}
	defer tr.CloseIdleConnections()
	httpClient := &http.Client{Transport: tr}
	centerBase := strings.TrimRight(*base, "/")
	httpOrigin := centerBase
	if strings.HasPrefix(centerBase, "wss://") {
		httpOrigin = "https://" + strings.TrimPrefix(centerBase, "wss://")
	}
	cfg.MeterUsage = true
	cfg.ToolHTTP, cfg.ToolBaseURL = httpClient, httpOrigin
	if *storeNetwork != "" {
		directory, err := storeclient.Connect("", *storeNetwork)
		if err != nil {
			fmt.Fprintln(log, err)
			return 2
		}
		defer directory.CloseIdleConnections()
		cfg.ListExecutors = directory.WorkerExecutors
	}

	var keyClient *keyservice.Client
	if hasKeyService {
		keyClient, err = keyservice.Connect(*keySocket, *keyNetwork, os.Getenv("ZEROLOOP_KEY_SERVICE_TOKEN"))
		if err != nil {
			fmt.Fprintln(log, err)
			return 2
		}
		defer keyClient.Close()
	}
	if keyClient == nil || cfg.Model != "" && (os.Getenv("ZEROLOOP_IMAGE_MODEL") != cfg.Model || os.Getenv("ZEROLOOP_IMAGE_MODEL_URL") != cfg.BaseURL) {
		fmt.Fprintln(log, "encrypted chat requires Key Service and an approved model and endpoint")
		return 2
	}
	client := &centerworker.Client{Profiles: len(catalog) > 0, HTTP: httpClient, BaseURL: centerBase}
	cfg.ReplyKeys = keyClient
	if len(catalog) > 0 || cfg.Provider == "responses" || cfg.Profile == workeragent.DeepSeekProfile {
		cfg.Previews = &workeragent.PreviewChannel{Keys: keyClient, Sender: client}
	}
	cfg.Images, err = workeragent.NewImageReader(keyClient, httpClient, httpOrigin)
	if err != nil {
		fmt.Fprintln(log, err)
		return 2
	}
	if !*dev {
		cfg.WorkspaceKeys, cfg.MigrateWorkspaceState = keyClient, *migrate
	}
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
		signKey, err := loadSignKey(*signKeyFile)
		if err != nil {
			fmt.Fprintln(log, err)
			return 1
		}
		root, err := edgeauth.LoadPublic(*bindingRoot)
		if err != nil {
			fmt.Fprintln(log, "job submission requires a trusted binding root:", err)
			return 1
		}
		cfg.Jobs = &workeragent.JobClient{
			WorkerID: workerID, HTTP: httpClient, BaseURL: httpOrigin, SignKey: signKey, KeyService: keyClient,
			Keys:       &edgeauth.Directory{HTTP: httpClient, Origin: httpOrigin, Root: root},
			PendingDir: filepath.Join(*stateDir, "pending-jobs"),
		}
	}

	stateCtx, stopState := context.WithCancel(ctx)
	defer stopState()
	cfg.OnStateChange = observeAgentState(stateCtx, client.PublishState)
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

	client.Post = sess.Post
	client.InspectContext = sess.ContextUsage
	client.Control = sess.Control
	client.RequestCompact = sess.RequestCompact
	if renewal != nil {
		client.CertificateChanged = renewal.Changed
		go renewal.Run(stateCtx)
	}
	if err := client.RunUntilStopped(ctx); err != nil && !errors.Is(err, context.Canceled) {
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
	DeepSeek               *storeprotocol.DeepSeekOptions `json:"deepseek"`
	Profile                string                         `json:"model_profile"`
	ReasoningEffort        string                         `json:"model_reasoning_effort"`
	IntentEnabled          *bool                          `json:"intent_enabled"`
	PromptCacheBreakpoints *bool                          `json:"prompt_cache_breakpoints"`
	BaseURL                string                         `json:"base_url"`
	Model                  string                         `json:"model"`
	Provider               string                         `json:"provider"`
	APIKeyEnv              string                         `json:"api_key_env"`
	CAFile                 string                         `json:"ca_file"`
	TimeoutSeconds         int                            `json:"timeout_seconds"`
}

func cacheBreakpointsEnabled(provider string, configured *bool) bool {
	if configured != nil {
		return *configured
	}
	return provider == "responses"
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
	cfg = workeragent.Config{
		DeepSeek:               c.DeepSeek,
		Profile:                c.Profile,
		IntentEnabled:          c.IntentEnabled == nil || *c.IntentEnabled,
		PromptCacheBreakpoints: cacheBreakpointsEnabled(c.Provider, c.PromptCacheBreakpoints),
		BaseURL:                c.BaseURL, Model: c.Model, Provider: c.Provider, APIKeyEnv: c.APIKeyEnv, CAFile: c.CAFile,
		ReasoningEffort: c.ReasoningEffort, Timeout: time.Duration(c.TimeoutSeconds) * time.Second,
	}
	return cfg, cfg.ValidateProfile()
}
