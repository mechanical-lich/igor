//go:build unix

package commands

import (
	"os/exec"
	"syscall"
)

// apart starts the program in a session of its own. That gives it a process group,
// so that everything it starts can be stopped with it, and takes away the
// terminal: a program that wants to ask for a password there, as ssh does, fails
// at once instead of writing over the screen and waiting for an answer.
func apart(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
}

func killGroup(cmd *exec.Cmd) { _ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
