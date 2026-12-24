// zeroloop-executor connects to Center over the restricted Executor WSS protocol
// and runs Bash and registered tasks locally after Worker signature checks.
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
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/akzj/zeroloop/internal/centerprotocol"

	"github.com/akzj/zeroloop/internal/centeridentity"
	"github.com/akzj/zeroloop/internal/centersecret"
	"github.com/akzj/zeroloop/internal/centertask"
	"github.com/akzj/zeroloop/internal/edgeauth"
	"github.com/akzj/zeroloop/internal/executor/centerexecutor"
	"github.com/akzj/zeroloop/internal/executor/remoteexec"
	"github.com/akzj/zeroloop/internal/storeprotocol"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], os.Stderr))
}

func run(ctx context.Context, args []string, log io.Writer) int {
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
		fmt.Fprintln(log, "usage: zeroloop-executor -url URL -cert FILE -key FILE -ca FILE -worker-trust FILE -binding-root FILE -hpke-key FILE -outbox DIR -config FILE [-shell-dir DIR] [-replay-file FILE] [-seal-dir DIR]")
	}
	base := flags.String("url", "", "Center Executor HTTPS origin")
	certFile := flags.String("cert", "", "Executor client certificate PEM")
	keyFile := flags.String("key", "", "Executor client key PEM")
	caFile := flags.String("ca", "", "Center server CA PEM")
	workerTrust := flags.String("worker-trust", "", "JSON configuration of trusted Worker signing public keys")
	config := flags.String("config", "", "operator-managed task registry")
	replayFile := flags.String("replay-file", "", "optional durable replay guard path (default: in-memory)")
	sealDir := flags.String("seal-dir", "", "optional local mirror directory for sealed stdout")
	bindingRoot := flags.String("binding-root", "", "trusted HPKE binding signer public key PEM")
	hpkeKey := flags.String("hpke-key", "", "Executor HPKE private key file")
	outbox := flags.String("outbox", "", "directory for pending encrypted results")
	shellDir := flags.String("shell-dir", ".", "host working directory for shell jobs")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *base == "" || *certFile == "" || *keyFile == "" || *caFile == "" || *workerTrust == "" || *config == "" || *bindingRoot == "" || *hpkeKey == "" || *outbox == "" || flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	opts := connectOpts{
		base: *base, certFile: *certFile, keyFile: *keyFile, caFile: *caFile,
		workerTrustPath: *workerTrust, configPath: *config, replayFile: *replayFile,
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
	bindingRoot, hpkeKey, outbox                                             string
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
	httpClient, cert, origin, executorID, err := executorHTTP(base, certFile, keyFile, caFile)
	if err != nil {
		return err
	}
	defer httpClient.CloseIdleConnections()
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
	if replayFile == "" {
		replay, err = centertask.OpenFileReplay(filepath.Join(opts.outbox, "replay"))
		if err != nil {
			return err
		}
	}
	outbox := resultOutbox{client: httpClient, origin: origin, dir: opts.outbox}
	client := &centerexecutor.Client{
		Push:        true,
		HTTP:        httpClient,
		BaseURL:     origin,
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
		Launch: func(ctx context.Context, offer centerexecutor.Offer) (centertask.Payload, []byte, error) {
			return loadSignedOffer(ctx, httpClient, origin, offer)
		},
		Execute: func(ctx context.Context, offer centerexecutor.Offer, p centertask.Payload) (int, string, error) {
			if p.TargetID == "" || p.Permission == "" {
				return 0, "", centertask.ErrInvalid
			}
			if p.JobID != offer.JobID || p.Permission != offer.ContentRef || p.Purpose != offer.ContentRef {
				return 0, "", centertask.ErrInvalid
			}
			input, err := openSealedTask(ctx, httpClient, origin, offer, p, keys)
			if errors.Is(err, centersecret.ErrDenied) || errors.Is(err, centersecret.ErrInvalid) || errors.Is(err, centertask.ErrInvalid) {
				fmt.Fprintf(log, "job %q from Worker %q could not open its sealed input: %v\n", p.JobID, p.WorkerID, err)
				return 125, "", nil
			}
			if err != nil {
				return 0, "", err
			}
			outputKey, err := directory.Key(ctx, edgeauth.OutputSubject, edgeauth.Output)
			if err != nil {
				return 1, "", err
			}
			control := jobControl{client: httpClient, origin: origin, offer: offer, key: outputKey}
			result, err := trackJob(ctx, control, func(runCtx context.Context, out *jobOutput) executionResult {
				if p.Version == centertask.VersionShellV1 {
					if err := centerprotocol.ValidateShell(input); err != nil {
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
			if len(result.output) > centerprotocol.MaxJobOutput {
				result.output = result.output[:centerprotocol.MaxJobOutput]
			}
			env, err := centersecret.SealEdge(centersecret.Scope{JobID: offer.JobID, Purpose: centersecret.FinalOutput}, []byte(result.output), outputKey)
			if err != nil {
				return 1, "", err
			}
			if err := outbox.save(offer, result.code, env); err != nil {
				return 1, "", err
			}
			if err := mirrorSealedLogs(opts, offer.JobID, env); err != nil {
				fmt.Fprintln(log, "could not mirror sealed output:", err)
			}
			logsRef, err := uploadSealedLogs(ctx, httpClient, origin, offer.JobID, env)
			if err != nil {
				return 1, "", err
			}
			return result.code, logsRef, nil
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
	for ctx.Err() == nil {
		if err := client.Run(ctx); err != nil && ctx.Err() == nil {
			fmt.Fprintln(log, "Executor connection:", err)
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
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
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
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

func loadSignedOffer(ctx context.Context, client *http.Client, httpsOrigin string, offer centerexecutor.Offer) (centertask.Payload, []byte, error) {
	if client == nil || httpsOrigin == "" || offer.JobID == "" {
		return centertask.Payload{}, nil, centertask.ErrInvalid
	}
	var raw []byte
	if offer.Pushed != nil {
		raw = offer.Pushed.Signed
	}
	if len(raw) == 0 {
		var err error
		raw, err = fetchJobContent(ctx, client, httpsOrigin+"/v1/jobs/"+offer.JobID+"/signed", 64<<10)
		if err != nil {
			return centertask.Payload{}, nil, err
		}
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

func openSealedTask(ctx context.Context, client *http.Client, httpsOrigin string, offer centerexecutor.Offer, p centertask.Payload, keys map[string]*ecdh.PrivateKey) (string, error) {
	var raw []byte
	if offer.Pushed != nil {
		raw = offer.Pushed.Sealed
	}
	if len(raw) == 0 {
		var err error
		raw, err = fetchJobContent(ctx, client, httpsOrigin+"/v1/jobs/"+offer.JobID+"/sealed", 1<<20)
		if err != nil {
			return "", err
		}
	}
	env, err := storeprotocol.DecodeSealed(raw)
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
	return string(plain), nil
}

func fetchJobContent(ctx context.Context, client *http.Client, endpoint string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("fetch task content: HTTP %d", res.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, limit+1))
	if err == nil && int64(len(raw)) > limit {
		return nil, centertask.ErrInvalid
	}
	return raw, err
}
