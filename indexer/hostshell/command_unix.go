//go:build unix

package hostshell

import (
	"os/exec"
	"syscall"
)

// Name returns the command language used by the workspace shell.
func Name() string { return "sh" }

// Guidance describes the host shell's syntax for tool callers.
func Guidance() string { return "Use POSIX sh -c syntax, not Bash extensions." }

// Command prepares a noninteractive host command.
func Command(script string) *Cmd { return &Cmd{Cmd: exec.Command("sh", "-c", script)} }

// HookCommand preserves the fixed interpreter for trusted Unix hooks.
func HookCommand(script string) *Cmd { return &Cmd{Cmd: exec.Command("/bin/sh", "-c", script)} }

type processTree struct{}

func (processTree) start(cmd *exec.Cmd) error {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return cmd.Start()
}

func (processTree) kill(cmd *exec.Cmd) {
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}

func (processTree) close() {}
