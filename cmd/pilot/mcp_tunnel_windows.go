//go:build windows

package main

import (
	"os/exec"
	"syscall"
)

// mcpTunnelProcess builds the tunnel process: the command text runs in
// cmd.exe. The command line is given as it is (/S /C "TEXT"): the argument
// quoting of os/exec does not fit the parsing of cmd.exe. Windows has no
// process group here, so the stop reaches the shell process only.
func mcpTunnelProcess(command string) *exec.Cmd {
	cmd := exec.Command("cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `cmd.exe /S /C "` + command + `"`}
	return cmd
}

// mcpTunnelSignal kills the tunnel process: Windows has no terminate signal
// for another process.
func mcpTunnelSignal(cmd *exec.Cmd, _ bool) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
