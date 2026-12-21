// zeroloop-executor hosts existing operator-registered task protocols and the
// Center-facing WSS client. Old Hub/SSH modes stay separate from Center.
package main

import (
	"context"
	"crypto/ed25519"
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
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/akzj/zeroloop/internal/centerexecutor"
	"github.com/akzj/zeroloop/internal/centertask"
	"github.com/akzj/zeroloop/internal/remoteexec"
	"github.com/akzj/zeroloop/internal/workerhub"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, in io.Reader, out, log io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(log, "usage: zeroloop-executor connect … | serve … | center -url URL -cert FILE -key FILE -ca FILE -worker-pub FILE -config FILE")
		return 2
	}
	flags := flag.NewFlagSet(args[0], flag.ContinueOnError)
	flags.SetOutput(log)
	switch args[0] {
	case "connect":
		base := flags.String("hub", "", "middle service worker HTTPS origin")
		id := flags.String("id", "", "registered worker identity")
		config := flags.String("config", "", "operator-managed task registry")
		ca := flags.String("hub-ca", "", "optional PEM CA file for the middle service")
		tokenEnv := flags.String("token-env", "ZEROLOOP_WORKER_TOKEN", "worker token environment variable")
		if flags.Parse(args[1:]) != nil || *config == "" || flags.NArg() != 0 {
			return 2
		}
		registry, err := remoteexec.Load(*config)
		if err == nil {
			err = workerhub.Connect(ctx, *base, *id, *tokenEnv, *ca, registry, log)
		}
		if err != nil && !errors.Is(err, context.Canceled) {
			fmt.Fprintln(log, err)
			return 1
		}
		return 0
	case "serve":
		config := flags.String("config", "", "absolute path to operator-managed task registry")
		if flags.Parse(args[1:]) != nil || *config == "" || flags.NArg() != 0 {
			return 2
		}
		if original := os.Getenv("SSH_ORIGINAL_COMMAND"); original != "" && original != remoteexec.Command {
			fmt.Fprintln(log, "unexpected SSH command")
			return 2
		}
		registry, err := remoteexec.Load(*config)
		if err != nil {
			fmt.Fprintln(log, err)
			return 2
		}
		if err := registry.Serve(ctx, in, out); err != nil {
			fmt.Fprintln(log, err)
			return 1
		}
		return 0
	case "center":
		base := flags.String("url", "", "Center Executor HTTPS origin")
		certFile := flags.String("cert", "", "Executor client certificate PEM")
		keyFile := flags.String("key", "", "Executor client key PEM")
		caFile := flags.String("ca", "", "Center server CA PEM")
		workerPub := flags.String("worker-pub", "", "trusted Worker Ed25519 public key PEM")
		config := flags.String("config", "", "operator-managed task registry")
		if flags.Parse(args[1:]) != nil || *base == "" || *certFile == "" || *keyFile == "" || *caFile == "" || *workerPub == "" || *config == "" || flags.NArg() != 0 {
			return 2
		}
		if err := runCenter(ctx, *base, *certFile, *keyFile, *caFile, *workerPub, *config, log); err != nil && !errors.Is(err, context.Canceled) {
			fmt.Fprintln(log, err)
			return 1
		}
		return 0
	default:
		fmt.Fprintln(log, "unknown executor subcommand")
		return 2
	}
}

func runCenter(ctx context.Context, base, certFile, keyFile, caFile, workerPubPath, configPath string, log io.Writer) error {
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
	client := &centerexecutor.Client{
		HTTP:    &http.Client{Transport: tr},
		BaseURL: strings.TrimRight(base, "/"),
		Verify: func(p centertask.Payload, sig []byte) error {
			return centertask.Verify(pub, p, sig, time.Now(), nil)
		},
		Launch: func(ctx context.Context, offer centerexecutor.Offer) (centertask.Payload, []byte, error) {
			return loadSignedOffer(ctx, offer)
		},
		Execute: func(ctx context.Context, offer centerexecutor.Offer, p centertask.Payload) (int, string, error) {
			if p.TargetID == "" || p.Permission == "" {
				return 0, "", centertask.ErrInvalid
			}
			// ContentRef is the operator-registered task id, not a script.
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
	fmt.Fprintln(log, "zeroloop-executor center mode connected")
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

// loadSignedOffer expects a sidecar JSON next to the content reference in
// development fixtures. Production stores sealed content separately.
func loadSignedOffer(_ context.Context, offer centerexecutor.Offer) (centertask.Payload, []byte, error) {
	raw, err := os.ReadFile(offer.ContentRef + ".sig.json")
	if err != nil {
		return centertask.Payload{}, nil, err
	}
	var body struct {
		Payload centertask.Payload `json:"payload"`
		Sig     []byte             `json:"signature"`
	}
	if json.Unmarshal(raw, &body) != nil || len(body.Sig) == 0 {
		return centertask.Payload{}, nil, centertask.ErrInvalid
	}
	return body.Payload, body.Sig, nil
}
