// Package remoteexec runs operator-defined tasks and provides a single-session SSH transport.
package remoteexec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
)

const (
	Command       = "zeroloop-worker-v1"
	version       = 1
	maxRequest    = 4096
	maxConfig     = 128 * 1024
	MaxOutput     = 64 * 1024
	MaxShellBytes = 128 << 10
	maxResponse   = 1024 * 1024
)

var identifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,63}$`)

func ValidTask(name string) bool { return identifier.MatchString(name) }

// ValidateShell limits the script's decoded bytes, including any here-document.
func ValidateShell(script string) error {
	if len(script) > MaxShellBytes {
		return fmt.Errorf("shell script exceeds %d bytes", MaxShellBytes)
	}
	if strings.TrimSpace(script) == "" {
		return fmt.Errorf("shell script is empty")
	}
	return nil
}

type request struct {
	Version int    `json:"version"`
	Task    string `json:"task"`
}

type Result struct {
	Version   int    `json:"version"`
	Stdout    string `json:"stdout,omitempty"`
	Stderr    string `json:"stderr,omitempty"`
	ExitCode  *int   `json:"exit_code,omitempty"`
	Error     string `json:"error,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

func decode(r io.Reader, limit int64, dst any) error {
	raw, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > limit {
		return fmt.Errorf("message too large")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return err
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return fmt.Errorf("expected exactly one JSON object")
	}
	return nil
}
