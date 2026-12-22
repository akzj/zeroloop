// zeroloop-executor connects to Center over the restricted Executor WSS protocol
// and runs Bash and registered tasks locally after Worker signature checks.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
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

	"github.com/akzj/zeroloop/internal/centerexecutor"
	"github.com/akzj/zeroloop/internal/centerkeysvc"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centerstore"
	"github.com/akzj/zeroloop/internal/centertask"
	"github.com/akzj/zeroloop/internal/remoteexec"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], os.Stderr))
}

func run(ctx context.Context, args []string, log io.Writer) int {
	if len(args) > 0 && args[0] == "log-access" {
		return logAccess(ctx, args[1:], log)
	}
	flags := flag.NewFlagSet("zeroloop-executor", flag.ContinueOnError)
	flags.SetOutput(log)
	flags.Usage = func() {
		fmt.Fprintln(log, "usage: zeroloop-executor -url URL -cert FILE -key FILE -ca FILE -worker-trust FILE -config FILE [-shell-dir DIR] [-replay-file FILE] [-seal-dir DIR]")
	}
	base := flags.String("url", "", "Center Executor HTTPS origin")
	certFile := flags.String("cert", "", "Executor client certificate PEM")
	keyFile := flags.String("key", "", "Executor client key PEM")
	caFile := flags.String("ca", "", "Center server CA PEM")
	workerTrust := flags.String("worker-trust", "", "JSON configuration of trusted Workers and their seal settings")
	config := flags.String("config", "", "operator-managed task registry")
	replayFile := flags.String("replay-file", "", "optional durable replay guard path (default: in-memory)")
	sealDir := flags.String("seal-dir", "", "optional local mirror directory for sealed stdout")
	keySocket := flags.String("key-service-socket", "", "Key Service Unix socket for final job logs")
	shellDir := flags.String("shell-dir", ".", "host working directory for shell jobs")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *base == "" || *certFile == "" || *keyFile == "" || *caFile == "" || *workerTrust == "" || *config == "" || flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	opts := connectOpts{
		base: *base, certFile: *certFile, keyFile: *keyFile, caFile: *caFile,
		workerTrustPath: *workerTrust, configPath: *config, replayFile: *replayFile,
		sealDir:   *sealDir,
		shellDir:  *shellDir,
		keySocket: *keySocket,
	}
	if err := connect(ctx, opts, log); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(log, err)
		return 1
	}
	return 0
}

type connectOpts struct {
	keySocket                                                                string
	base, certFile, keyFile, caFile, workerTrustPath, configPath, replayFile string
	sealDir                                                                  string
	shellDir                                                                 string
}

func connect(ctx context.Context, opts connectOpts, log io.Writer) error {
	base, certFile, keyFile, caFile := opts.base, opts.certFile, opts.keyFile, opts.caFile
	configPath, replayFile := opts.configPath, opts.replayFile
	registry, err := remoteexec.Load(configPath)
	if err != nil {
		return err
	}
	shellDir, err := filepath.Abs(opts.shellDir)
	if err != nil {
		return err
	}
	info, err := os.Stat(shellDir)
	if err != nil {
		return fmt.Errorf("shell directory: %w", err)
	}
	if !info.IsDir() {
		return errors.New("shell directory must be a directory")
	}
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return err
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil || len(leaf.URIs) != 1 || leaf.URIs[0].Scheme != "spiffe" {
		return errors.New("Executor certificate requires a node URI")
	}
	executorID, ok := strings.CutPrefix(leaf.URIs[0].Path, "/executor/")
	if !ok || executorID == "" || strings.Contains(executorID, "/") {
		return errors.New("Executor certificate requires an Executor node ID")
	}
	pemBytes, err := os.ReadFile(caFile)
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pemBytes) {
		return errors.New("no Center CA certificates")
	}
	trust, err := loadWorkerTrust(opts.workerTrustPath)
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
	var replay centertask.ReplayGuard
	if replayFile != "" {
		replay, err = centertask.OpenFileReplay(replayFile)
		if err != nil {
			return err
		}
	}
	var keyClient *centerkeysvc.Client
	if opts.keySocket != "" {
		keyClient, err = centerkeysvc.NewClient(opts.keySocket, os.Getenv("ZEROLOOP_KEY_SERVICE_TOKEN"))
		if err != nil {
			return err
		}
		defer keyClient.Close()
	}
	client := &centerexecutor.Client{
		HTTP:    httpClient,
		BaseURL: origin,
		Replay:  replay,
		Verify: func(p centertask.Payload, sig []byte) error {
			if err := trust.verify(executorID, p, sig, time.Now()); err != nil {
				fmt.Fprintf(log, "job %q from Worker %q rejected: %v\n", p.JobID, p.WorkerID, err)
				return err
			}
			return nil
		},
		Launch: func(ctx context.Context, offer centerexecutor.Offer) (centertask.Payload, []byte, error) {
			return loadSignedOffer(ctx, httpClient, httpsOrigin, offer)
		},
		Execute: func(ctx context.Context, offer centerexecutor.Offer, p centertask.Payload) (int, string, error) {
			if p.TargetID == "" || p.Permission == "" {
				return 0, "", centertask.ErrInvalid
			}
			if p.JobID != offer.JobID || p.Permission != offer.ContentRef || p.Purpose != offer.ContentRef {
				return 0, "", centertask.ErrInvalid
			}
			worker := trust[p.WorkerID]
			master, recipient := worker.master, worker.recipient
			input, err := openSealedTask(ctx, httpClient, httpsOrigin, offer, p, master, recipient)
			if errors.Is(err, centersecret.ErrDenied) || errors.Is(err, centersecret.ErrInvalid) || errors.Is(err, centertask.ErrInvalid) {
				fmt.Fprintf(log, "job %q from Worker %q could not open its sealed input: %v\n", p.JobID, p.WorkerID, err)
				return 125, "", nil
			}
			if err != nil {
				return 0, "", err
			}
			control := jobControl{client: httpClient, origin: httpsOrigin, offer: offer, master: master, recipient: recipient}
			result, err := trackJob(ctx, control, func(runCtx context.Context, out *jobOutput) executionResult {
				if p.Version == centertask.VersionShellV1 {
					if err := remoteexec.ValidateShell(input); err != nil {
						return executionResult{code: 125, output: err.Error()}
					}
					return runShell(runCtx, shellDir, input, out)
				}
				if p.Version != centertask.VersionTaskV1 {
					return executionResult{code: 125, output: "unsupported execution version"}
				}
				res := registry.Run(runCtx, input)
				if res.ExitCode == nil {
					return executionResult{code: 1, output: res.Stdout + res.Stderr + res.Error}
				}
				return executionResult{code: *res.ExitCode, output: res.Stdout + res.Stderr}
			})
			if err != nil {
				return 1, "", err
			}
			if len(result.output) > centerstore.MaxJobOutput {
				result.output = result.output[:centerstore.MaxJobOutput]
			}
			if result.output != "" {
				if err := control.publish(ctx, result.output); err != nil {
					return 1, "", err
				}
			}
			logsRef, err := uploadSealedLogs(ctx, httpClient, httpsOrigin, opts, offer.JobID, result.output, master, recipient, keyClient)
			if err != nil {
				return 1, "", err
			}
			return result.code, logsRef, nil
		},
	}
	fmt.Fprintln(log, "zeroloop-executor connected")
	return client.Run(ctx)
}

func sealTaskOutput(opts connectOpts, jobID, stdout string, master []byte, recipient [32]byte) (centersecret.Envelope, error) {
	plain := []byte(stdout)
	if len(plain) == 0 {
		plain = []byte("(empty)")
	}
	env, err := centersecret.Seal(master, recipient, plain)
	if err != nil {
		return centersecret.Envelope{}, err
	}
	return env, mirrorSealedLogs(opts, jobID, env)
}

func mirrorSealedLogs(opts connectOpts, jobID string, env centersecret.Envelope) error {
	if opts.sealDir == "" {
		return nil
	}
	if err := os.MkdirAll(opts.sealDir, 0o700); err != nil {
		return err
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return err
	}
	path := filepath.Join(opts.sealDir, jobID+".sealed.json")
	return os.WriteFile(path, raw, 0o600)
}

func uploadSealedLogs(ctx context.Context, client *http.Client, httpsOrigin string, opts connectOpts, jobID, stdout string, master []byte, recipient [32]byte, keyClient *centerkeysvc.Client) (string, error) {
	var env centersecret.Envelope
	var err error
	if keyClient == nil {
		env, err = sealTaskOutput(opts, jobID, stdout, master, recipient)
	} else {
		env, err = keyClient.Seal(ctx, jobID, []byte(stdout))
		if err == nil {
			err = mirrorSealedLogs(opts, jobID, env)
		}
	}
	if err != nil {
		return "", err
	}
	raw, err := json.Marshal(env)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, httpsOrigin+"/v1/jobs/"+jobID+"/logs", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("upload logs %d: %s", res.StatusCode, body)
	}
	var out struct {
		LogsRef string `json:"logs_ref"`
	}
	if json.Unmarshal(body, &out) != nil || out.LogsRef == "" {
		return "", errors.New("invalid logs upload response")
	}
	return out.LogsRef, nil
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
	if p.JobID != offer.JobID || p.Permission != offer.ContentRef || p.Purpose != offer.ContentRef {
		return centertask.Payload{}, nil, centertask.ErrInvalid
	}
	return p, append([]byte(nil), env.Signature...), nil
}

func openSealedTask(ctx context.Context, client *http.Client, httpsOrigin string, offer centerexecutor.Offer, p centertask.Payload, master []byte, recipient [32]byte) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, httpsOrigin+"/v1/jobs/"+offer.JobID+"/sealed", nil)
	if err != nil {
		return "", err
	}
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("sealed content %d", res.StatusCode)
	}
	env, err := centerstore.DecodeSealed(raw)
	if err != nil {
		return "", err
	}
	if p.ContentHash != centertask.HashContent(env.Ciphertext) {
		return "", centertask.ErrInvalid
	}
	plain, err := centersecret.Open(master, recipient, env)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}
