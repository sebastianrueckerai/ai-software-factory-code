//go:build unix

package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestWaitTimesOutOnARunningJob(t *testing.T) {
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cmd.Process.Kill(); cmd.Wait() }()
	var out bytes.Buffer
	pid := strconv.Itoa(cmd.Process.Pid)
	if code := runWait([]string{pid, "1"}, &out, 20*time.Millisecond); code != 124 || out.String() != "pid "+pid+" still running after 1s\n" {
		t.Fatalf("exit %d, output %q", code, out.String())
	}
}

// The worker is init: an orphaned job stays a zombie until killOthers.
func TestWaitCountsAZombieAsEnded(t *testing.T) {
	cmd := exec.Command("true")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	var out bytes.Buffer
	start := time.Now()
	if code := runWait([]string{strconv.Itoa(cmd.Process.Pid), "10"}, &out, 20*time.Millisecond); code != 0 || time.Since(start) > 5*time.Second {
		t.Fatalf("exit %d after %s, output %q", code, time.Since(start), out.String())
	}
}

// fixtureStat replaces the stat atomically and reports errors with t.Error, so
// it is safe from a goroutine and a reader never sees a half-written file.
func fixtureStat(t *testing.T, root, state, start string) {
	t.Helper()
	dir := filepath.Join(root, "7")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Error(err)
		return
	}
	// fields 3..22: state, then 18 numbers, then starttime (field 22)
	stat := "7 (a b) " + state + strings.Repeat(" 0", 18) + " " + start + " 0 0\n"
	f, err := os.CreateTemp(dir, "stat.*")
	if err != nil {
		t.Error(err)
		return
	}
	_, werr := f.WriteString(stat)
	if cerr := f.Close(); werr != nil || cerr != nil {
		t.Error(werr, cerr)
		return
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, "stat")); err != nil {
		t.Error(err)
	}
}

func TestWaitTreatsAReusedPidAsEnded(t *testing.T) {
	root := t.TempDir()
	fixtureStat(t, root, "S", "100")
	go func() {
		time.Sleep(100 * time.Millisecond)
		fixtureStat(t, root, "S", "200")
	}()
	var out bytes.Buffer
	if code := waitFor(7, 10*time.Second, root, &out, 10*time.Millisecond); code != 0 || !strings.HasPrefix(out.String(), "pid 7 ended after ") {
		t.Fatalf("exit %d, output %q", code, out.String())
	}
}
