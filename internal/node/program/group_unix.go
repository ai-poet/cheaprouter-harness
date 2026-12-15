//go:build !windows

package program

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// StartGroup starts command as the leader of its own process group (a job
// object on Windows) and returns the function that kills the whole group.
func StartGroup(command *exec.Cmd) (func(), error) {
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	kill := func() error {
		if command.Process == nil {
			return nil
		}
		groupErr := syscall.Kill(-command.Process.Pid, syscall.SIGKILL)
		if errors.Is(groupErr, syscall.ESRCH) {
			groupErr = nil
		}
		// The child can leave its original group even if descendants
		// remain in it. Use the process handle, not a potentially reused
		// numeric PID when cleanup runs after Wait.
		childErr := command.Process.Kill()
		if errors.Is(childErr, os.ErrProcessDone) {
			childErr = nil
		}
		return errors.Join(groupErr, childErr)
	}
	command.Cancel = kill
	if err := command.Start(); err != nil {
		return nil, err
	}
	return func() { _ = kill() }, nil
}
