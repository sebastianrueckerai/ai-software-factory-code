package codehealth_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
)

func git(t *testing.T, dir, date string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=a", "GIT_AUTHOR_EMAIL=a@b", "GIT_COMMITTER_NAME=a", "GIT_COMMITTER_EMAIL=a@b",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func day(d int) time.Time { return time.Date(2026, 12, d, 10, 0, 0, 0, time.UTC) }

// The history: c1 adds a.txt (1 line) and b.txt (2 lines); c2 renames b.txt to c.txt with one
// line added and adds the binary bin.dat; c3 is empty; the side branch's commit s1 adds f.txt
// and is not on the first parent; c4 adds m.txt (1 line); the merge m1 brings in f.txt (1 line).
func TestParseNumstatReadsRealGitOutput(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	dir := t.TempDir()
	git(t, dir, day(1).Format(time.RFC3339), "init", "-q", "-b", "main")
	write(t, dir, "a.txt", "a\n")
	write(t, dir, "b.txt", "x\ny\n")
	git(t, dir, day(1).Format(time.RFC3339), "add", ".")
	git(t, dir, day(1).Format(time.RFC3339), "commit", "-qm", "c1")
	c1 := git(t, dir, "", "rev-parse", "HEAD")
	git(t, dir, day(2).Format(time.RFC3339), "mv", "b.txt", "c.txt")
	write(t, dir, "c.txt", "x\ny\nz\n")
	if err := os.WriteFile(filepath.Join(dir, "bin.dat"), []byte{0, 1, 2, 0}, 0o644); err != nil {
		t.Fatal(err)
	}
	git(t, dir, day(2).Format(time.RFC3339), "add", ".")
	git(t, dir, day(2).Format(time.RFC3339), "commit", "-qm", "c2")
	c2 := git(t, dir, "", "rev-parse", "HEAD")
	git(t, dir, day(3).Format(time.RFC3339), "commit", "-q", "--allow-empty", "-m", "c3")
	git(t, dir, day(4).Format(time.RFC3339), "checkout", "-qb", "side")
	write(t, dir, "f.txt", "f\n")
	git(t, dir, day(4).Format(time.RFC3339), "add", ".")
	git(t, dir, day(4).Format(time.RFC3339), "commit", "-qm", "s1")
	git(t, dir, day(5).Format(time.RFC3339), "checkout", "-q", "main")
	write(t, dir, "m.txt", "m\n")
	git(t, dir, day(5).Format(time.RFC3339), "add", ".")
	git(t, dir, day(5).Format(time.RFC3339), "commit", "-qm", "c4")
	c4 := git(t, dir, "", "rev-parse", "HEAD")
	git(t, dir, day(6).Format(time.RFC3339), "merge", "-q", "--no-ff", "side", "-m", "m1")
	m1 := git(t, dir, "", "rev-parse", "HEAD")

	cmd := exec.Command("git", "log", "--first-parent", "-m", "-M", "-z", "--numstat", "--format=format:%x00commit %H %cI")
	cmd.Dir = dir
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	got, err := codehealth.ParseNumstat(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	want := []codehealth.Change{
		{Commit: m1, CommittedAt: day(6), Path: "f.txt", Added: 1},
		{Commit: c4, CommittedAt: day(5), Path: "m.txt", Added: 1},
		{Commit: c2, CommittedAt: day(2), Path: "bin.dat"},
		{Commit: c2, CommittedAt: day(2), Path: "c.txt", PreviousPath: "b.txt", Added: 1},
		{Commit: c1, CommittedAt: day(1), Path: "a.txt", Added: 1},
		{Commit: c1, CommittedAt: day(1), Path: "b.txt", Added: 2},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d changes, want %d: %+v", len(got), len(want), got)
	}
	key := func(c codehealth.Change) string { return c.Commit + c.Path }
	slices.SortFunc(got, func(a, b codehealth.Change) int { return strings.Compare(key(a), key(b)) })
	slices.SortFunc(want, func(a, b codehealth.Change) int { return strings.Compare(key(a), key(b)) })
	for i := range want {
		if !got[i].CommittedAt.Equal(want[i].CommittedAt) {
			t.Errorf("change %d time %v, want %v", i, got[i].CommittedAt, want[i].CommittedAt)
		}
		got[i].CommittedAt, want[i].CommittedAt = time.Time{}, time.Time{}
		if got[i] != want[i] {
			t.Errorf("change %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestParseNumstatNamesTheByteOfMalformedInput(t *testing.T) {
	const head = "\x00commit abc 2026-12-01T10:00:00Z\n"
	for _, c := range []struct{ name, in, want string }{
		{"a record before a header", "1\t0\ta.txt\x00", "byte 0"},
		{"a header without a date", "\x00commit abc\n", "byte 1"},
		{"a bad date", "\x00commit abc yesterday\n", "byte 1"},
		{"the zero time as a date", "\x00commit abc 0001-01-01T00:00:00+00:00\n", "byte 1: commit date 0001-01-01T00:00:00+00:00 is no date of a commit"},
		{"a record without tabs", head + "nonsense\x00", "byte 33"},
		{"counts that are not numbers", head + "x\t0\ta.txt\x00", "byte 33"},
		{"a half binary pair", head + "-\t0\ta.txt\x00", "byte 33"},
		{"a rename without paths", head + "1\t0\t\x00old\x00", "byte 33"},
		{"a path that is not UTF-8", head + "1\t0\ta\xffb.go\x00", `byte 33: path "a\xffb.go" is not UTF-8`},
		{"a rename to a path that is not UTF-8", head + "1\t0\t\x00old.go\x00n\xffew.go\x00", `byte 33: path "n\xffew.go" is not UTF-8`},
		{"a rename from a path that is not UTF-8", head + "1\t0\t\x00o\xffld.go\x00new.go\x00", `byte 33: path "o\xffld.go" is not UTF-8`},
	} {
		_, err := codehealth.ParseNumstat(strings.NewReader(c.in))
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want it to name %q", c.name, err, c.want)
		}
	}
}
