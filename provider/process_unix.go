//go:build unix

package provider

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// Helpers may be waiting on an SSH client or disk-copy process. Cancel the
// entire local invocation before allowing the operation to be retried.
func cancelProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}
