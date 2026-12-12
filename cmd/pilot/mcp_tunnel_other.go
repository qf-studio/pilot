//go:build !unix && !windows

package main

import "os/exec"

// mcpTunnelProcess builds the tunnel process: the command text runs in sh,
// with no process group on this system.
func mcpTunnelProcess(command string) *exec.Cmd {
	return exec.Command("sh", "-c", command)
}

// mcpTunnelSignal kills the tunnel process only: this system has no process
// group here.
func mcpTunnelSignal(cmd *exec.Cmd, _ bool) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
