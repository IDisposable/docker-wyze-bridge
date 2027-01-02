//go:build !linux

// Package proc configures the bridge's sidecar subprocesses (go2rtc,
// gwell-proxy). Process groups and Pdeathsig are Linux only; elsewhere
// the child is killed alone, and only through its context.
package proc

import "os/exec"

// Configure is a no-op outside Linux.
func Configure(cmd *exec.Cmd) {
	_ = cmd
}

// Stop kills the child.
func Stop(cmd *exec.Cmd) error { return Kill(cmd) }

// Kill kills the child.
func Kill(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return cmd.Process.Kill()
}
