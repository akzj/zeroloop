// zeroloop-worker runs the Agent inference engine and calls the model directly.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/akzj/zeroloop/internal/servicehttp"
	"github.com/akzj/zeroloop/internal/workeragent"
)

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, in io.Reader, out, log io.Writer) int {
	flags := flag.NewFlagSet("zeroloop-worker", flag.ContinueOnError)
	flags.SetOutput(log)
	flags.Usage = func() { fmt.Fprintln(log, "usage: zeroloop-worker -config FILE") }
	config := flags.String("config", "", "required inference configuration file")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *config == "" || flags.NArg() != 0 {
		flags.Usage()
		return 2
	}
	cfg, err := readConfig(*config)
	if err != nil {
		fmt.Fprintln(log, err)
		return 2
	}
	if err := workeragent.Run(ctx, cfg, in, out); err != nil {
		fmt.Fprintln(log, err)
		return 1
	}
	return 0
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
