//go:build unix

package main

import (
	"os/exec"
	"syscall"

	"github.com/qf-studio/pilot/internal/procgroup"
)

// mcpTunnelProcess builds the tunnel process: the command text runs in sh,
// in a process group of its own, so the stop reaches each child it starts
// (an ssh or aws process under the shell).
func mcpTunnelProcess(command string) *exec.Cmd {
	cmd := exec.Command("/bin/sh", "-c", command)
	procgroup.Configure(cmd)
	return cmd
}

// mcpTunnelSignal sends the terminate signal, or with kill the kill signal,
// to the process group of the tunnel.
func mcpTunnelSignal(cmd *exec.Cmd, kill bool) error {
	if kill {
		return procgroup.Kill(cmd, syscall.SIGKILL)
	}
	return procgroup.Kill(cmd, syscall.SIGTERM)
}
