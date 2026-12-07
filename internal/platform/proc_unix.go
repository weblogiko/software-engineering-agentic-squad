//go:build unix

package platform

import (
	"os/exec"
	"syscall"
)

// ownProcessGroup makes the child lead its own process group and makes
// cancellation kill the whole group, so a shell the Agent started does not
// outlive the Run.
func ownProcessGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}
