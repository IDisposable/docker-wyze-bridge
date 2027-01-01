//go:build linux

// Package proc configures the bridge's sidecar subprocesses (go2rtc,
// gwell-proxy) so that none of them, or their own children, outlive
// the bridge.
package proc

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
	"time"
)

// stopGrace is the time a child has to end after SIGTERM.
var stopGrace = StopGrace

// Configure sets up a child made with exec.CommandContext:
//   - Pdeathsig: the child gets SIGTERM when the bridge dies, also on a
//     panic or kill -9, so no orphan holds its ports at the next start.
//   - Setpgid: the child runs in its own process group, so Ctrl+C at a
//     terminal goes to the bridge alone, and Stop and Kill reach the
//     child's own children (ffmpeg) too.
//   - Cancel: a cancelled context stops the whole group.
func Configure(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Pdeathsig = syscall.SIGTERM
	cmd.SysProcAttr.Setpgid = true
	cmd.Cancel = func() error { return Stop(cmd) }
}

// Stop sends SIGTERM to the process group of a child that Configure set
// up, so that it can end its camera sessions, and SIGKILL after
// StopGrace. It does not wait.
func Stop(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	if err := signalGroup(cmd, syscall.SIGTERM); err != nil {
		return err
	}
	time.AfterFunc(stopGrace, func() { _ = Kill(cmd) })
	return nil
}

// Kill sends SIGKILL to the process group of a child that Configure
// set up.
func Kill(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return nil
	}
	return signalGroup(cmd, syscall.SIGKILL)
}

func signalGroup(cmd *exec.Cmd, sig syscall.Signal) error {
	err := syscall.Kill(-cmd.Process.Pid, sig)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}
	return err
}
