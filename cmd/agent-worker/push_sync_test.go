package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A sync that brought main in without its ancestry lands as a merge, so the
// pull request bills only the card's own files. Any other head is pushed as
// the session left it.
func TestEndPushRecordsAFlatSyncAsAMerge(t *testing.T) {
	run := func(args ...string) string {
		out, err := exec.Command("git", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
		}
		return strings.TrimSpace(string(out))
	}
	big := func(lines int, prefix string) []byte {
		rows := make([]string, lines)
		for i := range rows {
			rows[i] = prefix + "-line"
		}
		return []byte(strings.Join(rows, "\n") + "\n")
	}
	remote := filepath.Join(t.TempDir(), "remote.git")
	fork := filepath.Join(t.TempDir(), "fork.git")
	seed := t.TempDir()
	run("init", "-q", "-b", "main", seed)
	os.WriteFile(filepath.Join(seed, "keep.txt"), []byte("keep\n"), 0o644)
	run("-C", seed, "add", "-A")
	run("-C", seed, "-c", "user.name=Human", "-c", "user.email=h@h", "commit", "-q", "-m", "m0")
	run("clone", "-q", "--bare", seed, remote)
	run("clone", "-q", "--bare", remote, fork)
	m0 := run("-C", seed, "rev-parse", "HEAD")

	// the first session's pushed commit is the base of every second session;
	// each case gets its own branch, so one case's push moves no other's
	firstSession := func(branch string) string {
		e1 := workerEnv{taskID: "t1", sessionID: "s-1", author: "alice", title: "o", repoSHA: m0, branch: branch, repoURL: remote, pushURL: fork}
		first := filepath.Join(t.TempDir(), "first")
		if err := cloneBase(e1, first); err != nil {
			t.Fatal(err)
		}
		base, mainHead0, err := prepareRepo(first, e1)
		if err != nil || base != m0 {
			t.Fatalf("base %s main %s (%v), want base %s", base, mainHead0, err, m0)
		}
		os.WriteFile(filepath.Join(first, "own.txt"), []byte("own\n"), 0o644)
		p1, err := commitAndPush(first, e1, base, mainHead0, func() error { return nil }, fixedToken("t"))
		if err != nil {
			t.Fatal(err)
		}
		return p1
	}

	os.WriteFile(filepath.Join(seed, "keep.txt"), []byte("kept, changed on main\n"), 0o644)
	os.WriteFile(filepath.Join(seed, "big.txt"), big(150, "main"), 0o644)
	run("-C", seed, "add", "-A")
	run("-C", seed, "-c", "user.name=Human", "-c", "user.email=h@h", "commit", "-q", "-m", "m1 moves main")
	run("-C", seed, "push", "-q", remote, "main")
	run("-C", seed, "push", "-q", fork, "main")
	m1 := run("-C", seed, "rev-parse", "HEAD")

	for _, tc := range []struct {
		name    string
		agent   func(dir string)
		parents string // the pushed commit's parents, besides itself
		diff    string // git diff --name-only m1 <pushed>
	}{
		{name: "flat sync becomes a merge", agent: func(dir string) {
			run("-C", dir, "checkout", "-q", "origin/main", "--", "big.txt", "keep.txt")
			os.WriteFile(filepath.Join(dir, "own2.txt"), []byte("own2\n"), 0o644)
		}, parents: "p1 m1", diff: "own.txt\nown2.txt"},
		{name: "behind main with own work stays flat", agent: func(dir string) {
			os.WriteFile(filepath.Join(dir, "own.txt"), []byte("own\nand the session's edit\n"), 0o644)
		}, parents: "p1", diff: "own.txt"},
		{name: "a partial sync stays flat", agent: func(dir string) {
			run("-C", dir, "checkout", "-q", "origin/main", "--", "big.txt")
			os.WriteFile(filepath.Join(dir, "own2.txt"), []byte("own2\n"), 0o644)
		}, parents: "p1", diff: "big.txt\nown.txt\nown2.txt"},
		{name: "a conflicting sync stays flat", agent: func(dir string) {
			run("-C", dir, "checkout", "-q", "origin/main", "--", "big.txt")
			os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("kept, changed by the session\n"), 0o644)
			os.WriteFile(filepath.Join(dir, "own2.txt"), []byte("own2\n"), 0o644)
		}, parents: "p1", diff: "big.txt\nkeep.txt\nown.txt\nown2.txt"},
		{name: "a session that merged main passes through", agent: func(dir string) {
			os.WriteFile(filepath.Join(dir, "own.txt"), []byte("own\nand the session's edit\n"), 0o644)
			run("-C", dir, "add", "-A")
			run("-C", dir, "-c", "user.name=agent", "-c", "user.email=a@a", "commit", "-q", "-m", "own")
			run("-C", dir, "-c", "user.name=agent", "-c", "user.email=a@a", "merge", "-q", "--no-edit", "origin/main")
		}, parents: "p1 m1", diff: "own.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel() // each case clones and pushes its own branch: the rigs bound the suite's wait by running beside each other
			branch := "factory/t-sync-" + strings.ReplaceAll(strings.ReplaceAll(tc.name, " ", "-"), ",", "")
			p1 := firstSession(branch)
			tc.parents = strings.ReplaceAll(tc.parents, "p1", p1)
			tc.parents = strings.ReplaceAll(tc.parents, "m1", m1)
			e := workerEnv{taskID: "t1", sessionID: "s-2", author: "alice", title: "o",
				repoSHA: p1, branch: branch, repoURL: remote, pushURL: fork}
			dir := filepath.Join(t.TempDir(), "repo")
			if err := cloneBase(e, dir); err != nil {
				t.Fatal(err)
			}
			base, mainHead, err := prepareRepo(dir, e)
			if err != nil || base != p1 || mainHead != m1 {
				t.Fatalf("base %s main %s (%v), want %s and %s", base, mainHead, err, p1, m1)
			}
			tc.agent(dir)

			commit, err := commitAndPush(dir, e, base, mainHead, func() error { return nil }, fixedToken("t"))
			if err != nil {
				t.Fatal(err)
			}
			if got := run("-C", fork, "rev-list", "--parents", "-n", "1", commit); got != commit+" "+tc.parents {
				t.Fatalf("commit and parents = %q, want %q", got, commit+" "+tc.parents)
			}
			if got := run("-C", fork, "diff", "--name-only", m1+"..."+commit); got != tc.diff {
				t.Fatalf("change against main = %q, want %q", got, tc.diff)
			}
		})
	}
}
