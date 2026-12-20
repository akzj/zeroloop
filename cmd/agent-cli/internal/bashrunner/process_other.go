//go:build !unix

package bashrunner

import "os/exec"

func configureProcess(*exec.Cmd) {}
