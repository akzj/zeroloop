package main

import (
	"io"
	"testing"
)

func TestExecutorRejectsLegacyModes(t *testing.T) {
	for _, args := range [][]string{
		{},
		{"center"},
		{"connect"},
		{"serve"},
		{"infer"},
		{"run"},
		{"-url", "https://x"},
	} {
		if code := run(t.Context(), args, io.Discard); code != 2 {
			t.Fatalf("%v accepted: %d", args, code)
		}
	}
}
