// Package telemetry configures JSON logging for service processes.
package telemetry

import (
	"log/slog"
	"os"
)

// Configure keeps command output on stdout separate from operational logs.
func Configure(service string) {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)).With("service", service))
}
