// zeroloop-inference is a private gateway to an operator-configured LLM endpoint.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/akzj/zeroloop/internal/inference"
	"github.com/akzj/zeroloop/internal/servicehttp"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:9444", "private HTTPS listening address")
	cert := flag.String("tls-cert", "", "HTTPS certificate file")
	key := flag.String("tls-key", "", "HTTPS private key file")
	base := flag.String("upstream", "", "fixed LLM API base URL, including /v1 if required")
	models := flag.String("models", "", "comma-separated allowed upstream model names")
	tokenEnv := flag.String("token-env", "ZEROLOOP_INFERENCE_TOKEN", "environment variable holding middle-service credential")
	upstreamEnv := flag.String("upstream-key-env", "", "environment variable holding the upstream LLM key, if required")
	flag.Parse()
	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, *addr, *cert, *key, *base, *models, *tokenEnv, *upstreamEnv); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, addr, cert, key, base, models, tokenEnv, upstreamEnv string) error {
	token, err := servicehttp.Token(tokenEnv)
	if err != nil {
		return err
	}
	var upstream string
	if upstreamEnv != "" {
		upstream = os.Getenv(upstreamEnv)
		if upstream == "" {
			return fmt.Errorf("upstream key environment is not set")
		}
	}
	list := strings.Split(models, ",")
	for i := range list {
		list[i] = strings.TrimSpace(list[i])
	}
	g, err := inference.New(base, token, upstream, list)
	if err != nil {
		return err
	}
	return servicehttp.Serve(ctx, addr, cert, key, g.Handler())
}
