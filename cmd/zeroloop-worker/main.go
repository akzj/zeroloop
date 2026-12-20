// zeroloop-worker connects outbound to a hub or serves registered tasks over SSH.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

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
		fmt.Fprintln(log, "usage: zeroloop-worker connect -hub URL -id ID -config FILE | serve -config FILE | run -target SSH_ALIAS TASK")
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
	case "run":
		target := flags.String("target", "", "OpenSSH config alias")
		timeout := flags.Duration("timeout", 35*time.Second, "client deadline")
		if flags.Parse(args[1:]) != nil || flags.NArg() != 1 {
			return 2
		}
		client, err := remoteexec.NewClient(*target, *timeout)
		if err != nil {
			fmt.Fprintln(log, err)
			return 2
		}
		res := client.Run(ctx, flags.Arg(0))
		fmt.Fprint(out, res.Stdout)
		fmt.Fprint(log, res.Stderr)
		if res.Error != "" {
			fmt.Fprintln(log, res.Error)
			return 1
		}
		if res.Truncated {
			fmt.Fprintln(log, "worker output truncated")
		}
		return *res.ExitCode
	default:
		fmt.Fprintln(log, "unknown worker subcommand")
		return 2
	}
}
