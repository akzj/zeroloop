//go:build !unix

package jobprocess

import "os/exec"

func Configure(*exec.Cmd) {}
