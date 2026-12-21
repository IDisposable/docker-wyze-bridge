package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTakeCrashReport_None(t *testing.T) {
	dir := t.TempDir()
	r, err := takeCrashReport(dir)
	if err != nil || r != nil {
		t.Fatalf("got %v, %v; want nil, nil", r, err)
	}
	if err := os.WriteFile(filepath.Join(dir, crashLogName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r, err = takeCrashReport(dir)
	if err != nil || r != nil {
		t.Fatalf("empty file: got %v, %v; want nil, nil", r, err)
	}
}

func TestTakeCrashReport_MovesReport(t *testing.T) {
	dir := t.TempDir()
	var b strings.Builder
	b.WriteString("panic: boom\n\ngoroutine 1 [running]:\n")
	for range 100 {
		b.WriteString("main.f()\n")
	}
	if err := os.WriteFile(filepath.Join(dir, crashLogName), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := takeCrashReport(dir)
	if err != nil || r == nil {
		t.Fatalf("got %v, %v", r, err)
	}
	if !strings.HasPrefix(r.head, "panic: boom") || strings.Count(r.head, "\n") != crashLines-1 {
		t.Errorf("head has %d lines, starts %q", strings.Count(r.head, "\n")+1, r.head[:20])
	}
	if _, err := os.Stat(filepath.Join(dir, crashLogName)); !os.IsNotExist(err) {
		t.Errorf("crash.log still there: %v", err)
	}
	prev, err := os.ReadFile(r.path)
	if err != nil || string(prev) != b.String() {
		t.Errorf("crash.prev.log does not hold the full report: %v", err)
	}
}

func TestFirstLines(t *testing.T) {
	for _, c := range []struct {
		in   string
		n    int
		want string
	}{
		{"a\nb\nc\n", 2, "a\nb"},
		{"a\nb\n", 5, "a\nb"},
		{"a", 1, "a"},
	} {
		if got := firstLines(c.in, c.n); got != c.want {
			t.Errorf("firstLines(%q, %d) = %q, want %q", c.in, c.n, got, c.want)
		}
	}
}

// TestEnableCrashOutput_RecordsPanic runs itself as a child that crashes,
// then reads the report the runtime left.
func TestEnableCrashOutput_RecordsPanic(t *testing.T) {
	if dir := os.Getenv("CRASH_TEST_DIR"); dir != "" {
		if err := enableCrashOutput(dir); err != nil {
			os.Exit(3)
		}
		go func() { panic("crash test") }()
		select {}
	}
	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestEnableCrashOutput_RecordsPanic$")
	cmd.Env = append(os.Environ(), "CRASH_TEST_DIR="+dir)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("child did not crash:\n%s", out)
	}
	r, err := takeCrashReport(dir)
	if err != nil || r == nil {
		t.Fatalf("no report: %v", err)
	}
	if !strings.Contains(r.head, "panic: crash test") {
		t.Errorf("report does not show the panic:\n%s", r.head)
	}
}

func TestTakeCrashReport_SecondCrashReplacesPrev(t *testing.T) {
	dir := t.TempDir()
	for _, report := range []string{"panic: first\n", "panic: second\n"} {
		if err := os.WriteFile(filepath.Join(dir, crashLogName), []byte(report), 0o600); err != nil {
			t.Fatal(err)
		}
		r, err := takeCrashReport(dir)
		if err != nil || r == nil || r.head != strings.TrimSpace(report) {
			t.Fatalf("report %q: got %+v, %v", report, r, err)
		}
	}
	prev, err := os.ReadFile(filepath.Join(dir, crashPrevName))
	if err != nil || string(prev) != "panic: second\n" {
		t.Fatalf("crash.prev.log = %q, %v; want the second report", prev, err)
	}
}
