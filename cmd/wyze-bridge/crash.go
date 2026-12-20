package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
)

// The Go runtime writes the report of a crash it cannot recover (a
// panic no guard caught, or a fatal error such as a concurrent map
// write) to stderr and to crash.log in STATE_DIR. The next start logs
// the report and keeps it as crash.prev.log.
const (
	crashLogName  = "crash.log"
	crashPrevName = "crash.prev.log"
	// crashLines is how much of a report goes to the log and the event
	// log: the panic message and the first goroutine's stack.
	crashLines = 60
)

// crashReport is the crash a previous run left in STATE_DIR.
type crashReport struct {
	at   time.Time // when the crash was written
	head string    // the first crashLines lines
	path string    // where the full report is now
}

// takeCrashReport moves a non-empty crash.log in dir to crash.prev.log
// and returns its report. It returns nil when the last run did not
// crash.
func takeCrashReport(dir string) (*crashReport, error) {
	cur := filepath.Join(dir, crashLogName)
	info, err := os.Stat(cur)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if info.Size() == 0 {
		return nil, nil
	}
	b, err := os.ReadFile(cur)
	if err != nil {
		return nil, err
	}
	prev := filepath.Join(dir, crashPrevName)
	if err := os.Rename(cur, prev); err != nil {
		return nil, err
	}
	return &crashReport{at: info.ModTime(), head: firstLines(string(b), crashLines), path: prev}, nil
}

// enableCrashOutput sends the runtime's crash reports to a new, empty
// crash.log in dir.
func enableCrashOutput(dir string) error {
	f, err := os.OpenFile(filepath.Join(dir, crashLogName), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	defer f.Close() // SetCrashOutput keeps its own copy of the descriptor
	return debug.SetCrashOutput(f, debug.CrashOptions{})
}

// setupCrashOutput logs the crash the last run left, if any, and starts
// recording the next one. A failure costs only the crash file.
func setupCrashOutput(stateDir string) *crashReport {
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		log.Warn().Err(err).Str("dir", stateDir).Msg("crash report not recorded")
		return nil
	}
	report, err := takeCrashReport(stateDir)
	if err != nil {
		log.Warn().Err(err).Msg("cannot read the last crash report")
	}
	if report != nil {
		log.Error().
			Time("crashed_at", report.at).
			Str("file", report.path).
			Str("report", report.head).
			Msg("the last run crashed")
	}
	if err := enableCrashOutput(stateDir); err != nil {
		log.Warn().Err(err).Str("dir", stateDir).Msg("crash report not recorded")
	}
	return report
}

// message is the event log line for the crash.
func (r *crashReport) message() string {
	return fmt.Sprintf("the last run crashed at %s; full report in %s",
		r.at.Format(time.RFC3339), r.path)
}

func firstLines(s string, n int) string {
	lines := strings.SplitAfterN(s, "\n", n+1)
	if len(lines) <= n {
		return strings.TrimRight(s, "\n")
	}
	return strings.TrimRight(strings.Join(lines[:n], ""), "\n")
}
