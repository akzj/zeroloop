//go:build unix

package bashrunner

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

func configureProcess(command *exec.Cmd) {
	// A new process group alone still shares the host's controlling terminal.
	// A new session detaches Bash from it and makes Bash its own group leader,
	// so cancellation can still address the entire process group by PID.
	command.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	command.Cancel = func() error {
		err := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}
