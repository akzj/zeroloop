package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWorkerRejectsLegacyModes(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"center"},
		{"-config", "unused"},
		{"infer", "-config", "unused"},
		{"connect"},
		{"serve"},
		{"run"},
		{"-base-url", "https://unused.test"},
		{"-url", "https://x", "-cert", "a", "-key", "b", "-ca", "c"},
	} {
		var stderr bytes.Buffer
		if code := run(t.Context(), args, &stderr); code != 2 {
			t.Fatalf("unexpected arguments accepted: %v, exit %d stderr=%q", args, code, stderr.String())
		}
	}
}

func TestWorkerConfigDefaultsAndStrictFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "worker.json")
	write := func(raw string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"base_url":"https://model.example.test/v1","model":"fixture","ca_file":"model.pem"}`)
	c, err := readConfig(path)
	if err != nil || c.Provider != "chat" || c.Timeout != time.Minute || c.CAFile != filepath.Join(filepath.Dir(path), "model.pem") {
		t.Fatalf("bad defaults: %+v %v", c, err)
	}
	for _, raw := range []string{
		`{"base_url":"https://model.example.test/v1","model":"fixture","api_key":"not-a-config-field"}`,
		`{"base_url":"https://model.example.test/v1","model":"fixture","timeout_seconds":0}`,
		`{"base_url":"https://model.example.test/v1","model":"fixture","timeout_seconds":241}`,
		`{"base_url":"https://model.example.test/v1","model":"fixture"} {}`,
		`{"model":"fixture"}`,
		strings.Repeat(" ", maxConfigBytes+1),
	} {
		write(raw)
		if _, err := readConfig(path); err == nil {
			t.Fatal("invalid Worker config accepted")
		}
	}
}
