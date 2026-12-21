// zeroloop-task is the operator's SSH registered-task client, not a service.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/akzj/zeroloop/internal/remoteexec"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, out, log io.Writer) int {
	flags := flag.NewFlagSet("zeroloop-task", flag.ContinueOnError)
	flags.SetOutput(log)
	flags.Usage = func() { fmt.Fprintln(log, "usage: zeroloop-task -target SSH_ALIAS [-timeout DURATION] TASK") }
	target := flags.String("target", "", "OpenSSH config alias")
	timeout := flags.Duration("timeout", 35*time.Second, "client deadline")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	if flags.NArg() != 1 || *target == "" {
		flags.Usage()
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
}
