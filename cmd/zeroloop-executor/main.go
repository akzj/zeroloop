// zeroloop-executor connects to Center over the restricted Executor WSS protocol
// and runs Bash locally after Worker signature checks.
package main

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centerprotocol"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centertask"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/executor/centerexecutor"
	"github.com/akzj/zeroloop/internal/noderenewal"
	"github.com/akzj/zeroloop/internal/retry"
	"github.com/akzj/zeroloop/internal/storeprotocol"
	"github.com/akzj/zeroloop/internal/telemetry"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == fileJobArg {
		os.Exit(fileJob(os.Stdin, os.Stdout))
	}
	telemetry.Configure("executor")
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], os.Stderr))
}

func run(ctx context.Context, args []string, log io.Writer) int {
	if len(args) > 0 && args[0] == "service" {
		return serviceCommand(ctx, args[1:], log)
	}
	if len(args) > 0 && (args[0] == "join" || args[0] == "start") {
		return installedExecutor(ctx, args, log)
	}
	if len(args) > 0 && args[0] == "redeem" {
		return executorRedeem(ctx, args[1:], log)
	}
	if len(args) == 2 && args[0] == "hpke-keygen" {
		key, err := centersecret.LoadKey(args[1], true)
		if err != nil {
			fmt.Fprintln(log, err)
			return 1
		}
		fmt.Fprintln(os.Stdout, base64.StdEncoding.EncodeToString(key.PublicKey().Bytes()))
		return 0
	}
	if len(args) > 0 && args[0] == "log-access" {
		return logAccess(ctx, args[1:], log)
	}
	flags := flag.NewFlagSet("zeroloop-executor", flag.ContinueOnError)
	flags.SetOutput(log)
	flags.Usage = func() {
		fmt.Fprintln(log, "usage: zeroloop-executor -url URL -cert FILE -key FILE -ca FILE -worker-trust FILE -binding-root FILE -hpke-key FILE -outbox DIR [-renew-url URL -renew-ca FILE -node-ca FILE] [-shell-dir DIR] [-replay-file FILE] [-seal-dir DIR]")
	}
	base := flags.String("url", "", "Center Executor HTTPS origin")
	certFile := flags.String("cert", "", "Executor client certificate PEM")
	keyFile := flags.String("key", "", "Executor client key PEM")
	caFile := flags.String("ca", "", "Center server CA PEM")
	var renewal noderenewal.Options
	renewal.Flags(flags)
	workerTrust := flags.String("worker-trust", "", "JSON configuration of trusted Worker signing public keys")
	replayFile := flags.String("replay-file", "", "optional durable replay guard path (default: in-memory)")
	sealDir := flags.String("seal-dir", "", "optional local mirror directory for sealed stdout")
	bindingRoot := flags.String("binding-root", "", "trusted HPKE binding signer public key PEM")
	hpkeKey := flags.String("hpke-key", "", "Executor HPKE private key file")
	outbox := flags.String("outbox", "", "directory for pending encrypted results")
	maxTimeout := flags.Duration("max-job-timeout", 2*time.Hour, "maximum allowed shell timeout (1s-2h)")
	shellDir := flags.String("shell-dir", ".", "host working directory for shell jobs")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *maxTimeout < time.Second || *maxTimeout > 2*time.Hour || *base == "" || *certFile == "" || *keyFile == "" || *caFile == "" || *workerTrust == "" || *bindingRoot == "" || *hpkeKey == "" || *outbox == "" || flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	if !renewal.Valid() {
		fmt.Fprintln(log, "-renew-url, -renew-ca and -node-ca must be configured together")
		return 2
	}
	opts := connectOpts{maxTimeout: *maxTimeout,
		renewal: renewal,
		base:    *base, certFile: *certFile, keyFile: *keyFile, caFile: *caFile,
		workerTrustPath: *workerTrust, replayFile: *replayFile,
		sealDir:     *sealDir,
		shellDir:    *shellDir,
		bindingRoot: *bindingRoot, hpkeKey: *hpkeKey, outbox: *outbox,
	}
	if err := connect(ctx, opts, log); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(log, err)
		return 1
	}
	return 0
}

type connectOpts struct {
	maxTimeout                                                   time.Duration
	renewal                                                      noderenewal.Options
	bindingRoot, hpkeKey, outbox                                 string
	base, certFile, keyFile, caFile, workerTrustPath, replayFile string
	sealDir                                                      string
	shellDir                                                     string
}

func connect(ctx context.Context, opts connectOpts, log io.Writer) error {
	base, certFile, keyFile, caFile := opts.base, opts.certFile, opts.keyFile, opts.caFile
	replayFile := opts.replayFile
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
	httpClient, cert, origin, executorID, err := executorHTTP(base, certFile, keyFile, caFile)
	if err != nil {
		return err
	}
	defer httpClient.CloseIdleConnections()
	var renewal *noderenewal.Manager
	if opts.renewal.Enabled() {
		renewal, err = noderenewal.New(opts.renewal, centeridentity.Executor, certFile, cert)
		if err != nil {
			return err
		}
		tlsConfig := httpClient.Transport.(*http.Transport).TLSClientConfig
		tlsConfig.Certificates = nil
		tlsConfig.GetClientCertificate = renewal.ClientCertificate
	}
	trust, err := loadWorkerTrust(opts.workerTrustPath)
	if err != nil {
		return err
	}
	var replay centertask.ReplayGuard
	if replayFile != "" {
		replay, err = centertask.OpenFileReplay(replayFile)
		if err != nil {
			return err
		}
	}
	root, err := edgeauth.LoadPublic(opts.bindingRoot)
	if err != nil {
		return err
	}
	directory := &edgeauth.Directory{HTTP: httpClient, Origin: origin, Root: root}
	private, err := centersecret.LoadKey(opts.hpkeKey, true)
	if err != nil {
		return err
	}
	keys, err := centersecret.LoadKeyRing(filepath.Dir(opts.hpkeKey))
	if err != nil {
		return err
	}
	keys[centersecret.KeyID(private.PublicKey().Bytes())] = private
	if err := os.MkdirAll(opts.outbox, 0700); err != nil {
		return err
	}
	lock, err := lockExecutor(opts.outbox)
	if err != nil {
		return err
	}
	defer lock.Close()
	if replayFile == "" {
		replay, err = centertask.OpenFileReplay(filepath.Join(opts.outbox, "replay"))
		if err != nil {
			return err
		}
	}
	outbox := resultOutbox{client: httpClient, origin: origin, dir: opts.outbox}
	client := &centerexecutor.Client{
		Stopping:    ctx.Done(),
		Dial:        centerexecutor.WebSocketDialer(httpClient, origin),
		Replay:      replay,
		Recover:     outbox.recover,
		Acknowledge: outbox.ack,
		Verify: func(p centertask.Payload, sig []byte) error {
			if err := trust.verify(executorID, p, sig, time.Now()); err != nil {
				fmt.Fprintf(log, "job %q from Worker %q rejected: %v\n", p.JobID, p.WorkerID, err)
				return err
			}
			return nil
		},
		Execute: func(ctx context.Context, offer centerexecutor.Offer, p centertask.Payload) (centerprotocol.Result, error) {
			timeout := time.Duration(p.TimeoutSec) * time.Second
			if timeout == 0 {
				timeout = 2 * time.Minute
			} // legacy signed task
			if opts.maxTimeout > 0 && timeout > opts.maxTimeout {
				return centerprotocol.Result{ExitCode: 125}, nil
			}
			if p.TargetID == "" || p.Permission == "" {
				return centerprotocol.Result{}, centertask.ErrInvalid
			}
			if p.JobID != offer.JobID || p.Permission != offer.ContentRef || p.Purpose != offer.ContentRef {
				return centerprotocol.Result{}, centertask.ErrInvalid
			}
			input, err := openSealedCommand(offer, p, keys)
			if errors.Is(err, centersecret.ErrDenied) || errors.Is(err, centersecret.ErrInvalid) || errors.Is(err, centertask.ErrInvalid) {
				fmt.Fprintf(log, "job %q from Worker %q could not open its sealed input: %v\n", p.JobID, p.WorkerID, err)
				return centerprotocol.Result{ExitCode: 125}, nil
			}
			if err != nil {
				return centerprotocol.Result{}, err
			}
			outputKey, err := directory.Key(ctx, edgeauth.OutputSubject, edgeauth.Output)
			if err != nil {
				return centerprotocol.Result{}, err
			}
			control := jobControl{client: httpClient, origin: origin, offer: offer, key: outputKey}
			started := time.Now()
			slog.Info("job.started", "job_id", offer.JobID, "dispatch_id", offer.DispatchID)
			result, err := trackJob(ctx, control, func(runCtx context.Context, out *jobOutput) executionResult {
				if p.Version != centertask.VersionShellV1 {
					return executionResult{code: 125, output: "unsupported execution version"}
				}
				if err := centerprotocol.ValidateShell(input); err != nil {
					return executionResult{code: 125, output: err.Error()}
				}
				return runShellTimeout(runCtx, shellDir, input, out, timeout)
			})
			if err != nil {
				return centerprotocol.Result{}, err
			}
			executed := time.Now()
			slog.Info("job.executed", "job_id", offer.JobID, "dispatch_id", offer.DispatchID, "exit_code", result.code, "duration_ms", time.Since(started).Milliseconds())
			if len(result.output) > centerprotocol.MaxJobOutput {
				result.output = result.output[:centerprotocol.MaxJobOutput]
			}
			env, err := centersecret.SealEdge(centersecret.Scope{JobID: offer.JobID, Purpose: centersecret.FinalOutput}, []byte(result.output), outputKey)
			if err != nil {
				return centerprotocol.Result{}, err
			}
			if err := outbox.save(offer, result.code, result.cancelled, result.timedOut, env); err != nil {
				return centerprotocol.Result{}, err
			}
			if err := mirrorSealedLogs(opts, offer.JobID, env); err != nil {
				fmt.Fprintln(log, "could not mirror sealed output:", err)
			}
			upload := time.Now()
			var uploadRPC centerprotocol.RPCTrace
			logsRef, err := uploadWithTrace(ctx, httpClient, origin, offer.JobID, env, &uploadRPC)
			if err != nil {
				return centerprotocol.Result{}, err
			}
			var trace centerprotocol.ExecutorTrace
			if offer.SentUS > 0 && !offer.Received.IsZero() {
				trace = centerprotocol.ExecutorTrace{Prepare: started.Sub(offer.Received), Execute: executed.Sub(started), Seal: upload.Sub(executed), Upload: uploadRPC}
			}
			return centerprotocol.Result{Trace: trace, ExitCode: result.code, LogsRef: logsRef, TimedOut: result.timedOut, Cancelled: result.cancelled}, nil
		},
	}
	if err := edgeauth.SignedCall(ctx, httpClient, origin, edgeauth.BindPath, edgeauth.Bind, cert, private.PublicKey().Bytes(), &struct{}{}); err != nil {
		return err
	}
	_, _ = directory.Key(ctx, edgeauth.OutputSubject, edgeauth.Output)
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				_ = directory.Refresh(ctx, edgeauth.OutputSubject, edgeauth.Output, time.Minute)
			}
		}
	}()
	if renewal != nil {
		renewCtx, stopRenewal := context.WithCancel(ctx)
		defer stopRenewal()
		go renewal.Run(renewCtx)
	}
	var backoff retry.Backoff
	for ctx.Err() == nil {
		var changed <-chan struct{}
		if renewal != nil {
			changed = renewal.Changed()
			// A pooled TLS connection may still hold the preceding certificate.
			httpClient.CloseIdleConnections()
		}
		started := time.Now()
		if err := runConnection(ctx, changed, client.RunWithDrain); err != nil && ctx.Err() == nil {
			fmt.Fprintln(log, "Executor connection:", err)
		}
		if time.Since(started) >= 10*time.Second {
			backoff.Reset()
		}
		if backoff.Wait(ctx) != nil {
			break
		}
	}
	return ctx.Err()
}

func executorHTTP(base, certFile, keyFile, caFile string) (*http.Client, tls.Certificate, string, string, error) {
	cert, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, cert, "", "", err
	}
	leaf := cert.Leaf
	if leaf == nil || len(leaf.URIs) != 1 || leaf.URIs[0].Scheme != "spiffe" {
		return nil, cert, "", "", errors.New("Executor certificate requires a node URI")
	}
	id, ok := strings.CutPrefix(leaf.URIs[0].Path, "/executor/")
	if !ok || !centeridentity.ValidNodeID(id) {
		return nil, cert, "", "", errors.New("Executor certificate requires an Executor node ID")
	}
	pemBytes, err := os.ReadFile(caFile)
	if err != nil {
		return nil, cert, "", "", err
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pemBytes) {
		return nil, cert, "", "", errors.New("no Center CA certificates")
	}
	origin := strings.TrimRight(base, "/")
	if strings.HasPrefix(origin, "wss://") {
		origin = "https://" + strings.TrimPrefix(origin, "wss://")
	}
	parsed, err := url.Parse(origin)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
		return nil, cert, "", "", errors.New("Center Executor origin must be HTTPS or WSS")
	}
	tr := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, Certificates: []tls.Certificate{cert}}}
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return client, cert, origin, id, nil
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

func uploadSealedLogs(ctx context.Context, client *http.Client, httpsOrigin, jobID string, env centersecret.Envelope) (string, error) {
	return uploadWithTrace(ctx, client, httpsOrigin, jobID, env, nil)
}

func uploadWithTrace(ctx context.Context, client *http.Client, httpsOrigin, jobID string, env centersecret.Envelope, trace *centerprotocol.RPCTrace) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	raw, err := json.Marshal(env)
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, httpsOrigin+"/v1/jobs/"+jobID+"/logs", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	sent := time.Now()
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
	if trace != nil {
		trace.Observe(sent, time.Now(), res.Header)
	}
	if res.StatusCode != http.StatusOK {
		return "", uploadError{res.StatusCode}
	}
	var out struct {
		LogsRef string `json:"logs_ref"`
	}
	if json.Unmarshal(body, &out) != nil || out.LogsRef != jobID+"-logs" {
		return "", errors.New("invalid logs upload response")
	}
	return out.LogsRef, nil
}

func openSealedCommand(offer centerexecutor.Offer, p centertask.Payload, keys map[string]*ecdh.PrivateKey) (string, error) {
	env, err := storeprotocol.DecodeSealed(offer.Sealed)
	if err != nil {
		return "", err
	}
	if p.ContentHash != centertask.HashContent(env.SignedBytes()) {
		return "", centertask.ErrInvalid
	}
	plain, err := centersecret.OpenEdge(centersecret.Scope{JobID: p.JobID, Purpose: centersecret.Input, Ref: p.Permission}, env, keys)
	if err != nil {
		return "", err
	}
	input := string(plain)
	if p.ParamsHash == centertask.FileParamsHash() {
		if _, _, err := centerprotocol.DecodeFileJob(input); err != nil {
			return "", centertask.ErrInvalid
		}
	}
	return input, nil
}

// A signal requests the same dispatch boundary as certificate renewal. Only
// shutdown has a hard grace deadline. The outer reconnect loop sees cancellation
// immediately, while the existing connection can still confirm its last result.
func runConnection(parent context.Context, changed <-chan struct{}, run func(context.Context, <-chan struct{}) error) error {
	if err := parent.Err(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(parent))
	defer cancel()
	drain := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			return
		case <-changed:
			close(drain)
			select {
			case <-ctx.Done():
				return
			case <-parent.Done():
			}
		case <-parent.Done():
			close(drain)
		}
		timer := time.NewTimer(30 * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
			cancel()
		}
	}()
	return run(ctx, drain)
}
