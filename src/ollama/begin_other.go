//go:build !windows

package ollama

import (
	"os/exec"
	"syscall"
	"time"
)

// begin starts it in a group of its own, so that the programs that it starts
// itself end with it.
func begin(cmd *exec.Cmd) (kill func(ended <-chan struct{}), err error) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	group := -cmd.Process.Pid
	return func(ended <-chan struct{}) {
		_ = syscall.Kill(group, syscall.SIGTERM)
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
		}
		_ = syscall.Kill(group, syscall.SIGKILL)
		select {
		case <-ended:
		case <-time.After(5 * time.Second):
		}
	}, nil
}
