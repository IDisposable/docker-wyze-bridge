//go:build linux

// Package proc configures the bridge's sidecar subprocesses (go2rtc,
// gwell-proxy) so that none of them, or their own children, outlive
// the bridge.
package proc

import (
	"os/exec"
	"syscall"
)

// Configure sets up a child made with exec.CommandContext:
//   - Pdeathsig: the child gets SIGTERM when the bridge dies, also on a
//     panic or kill -9, so no orphan holds its ports at the next start.
//   - Setpgid: the child runs in its own process group, so Ctrl+C at a
//     terminal goes to the bridge alone, and Kill reaches the child's
//     own children (ffmpeg) too.
//   - Cancel: a cancelled context kills the whole group.
func Configure(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGTERM
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error { return Kill(cmd) }
}

// Kill sends SIGKILL to the process group of a child that Configure
// set up.
func Kill(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
