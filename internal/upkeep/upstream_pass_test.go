package upkeep_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
)

// pullOn opens a pull request on the code repository whose head holds main's files with
// change on top, and returns its head.
func (b *bumpRig) pullOn(branch string, change map[string]string) string {
	b.t.Helper()
	files := map[string]string{}
	for k, v := range change {
		files[k] = v
	}
	b.fj.SetBranch(bumpRepo, branch, b.fj.Branch(bumpRepo, "main"))
	head := b.fj.Commit(bumpRepo, branch, "a human's change", files)
	b.fj.AddPull(bumpRepo, bumpRepo, branch, "main", "someone", "a human's change")
	return head
}

// copyPass runs the copy pass.
func (b *bumpRig) copyPass() error {
	b.t.Helper()
	return b.runner.CopyUpstreamHeads(b.t.Context())
}

// mainCopied runs the pass once, which copies what main holds, and forgets that copy.
func (b *bumpRig) mainCopied() {
	b.t.Helper()
	if err := b.copyPass(); err != nil {
		b.t.Fatal(err)
	}
	b.copies = nil
}

func (b *bumpRig) upstreamStatuses(head string) []forgetest.Status {
	var out []forgetest.Status
	for _, s := range b.fj.Repo(bumpRepo).Statuses[head] {
		if s.Context == "factory/upstream" {
			out = append(out, s)
		}
	}
	return out
}

// A human's pull request that adds a build input gets its head copied into the store before
// its checks read it: success when the copy made every line, failure naming the lines it
// could not make, and the later copy of a head clears the earlier failure. A head with nothing
// new to copy gets no status and runs no pod.
func TestAHumansPullRequestGetsItsNewBuildInputsCopiedAndAStatus(t *testing.T) {
	b := newBumpRig(t)
	b.mainCopied()
	b.copyLogs = []string{""}
	head := b.pullOn("adds-input", map[string]string{"upstream-files.txt": bumpGosecLine})
	if err := b.copyPass(); err != nil {
		t.Fatal(err)
	}
	got := b.upstreamStatuses(head)
	if len(got) != 1 || got[0].State != "success" || len(b.copies) != 1 {
		t.Fatalf("statuses %+v, copy pods %d; want one success after one copy", got, len(b.copies))
	}
	if err := b.copyPass(); err != nil || len(b.copies) != 1 {
		t.Fatalf("a head already copied was copied again: %v, pods %d", err, len(b.copies))
	}

	other := newBumpRig(t)
	other.mainCopied()
	other.copyLogs, other.copyExit = []string{bumpCopyFailed}, 1
	failing := other.pullOn("adds-input", map[string]string{"upstream-files.txt": bumpGosecLine})
	if err := other.copyPass(); err != nil {
		t.Fatal(err)
	}
	st := other.upstreamStatuses(failing)
	if len(st) != 1 || st[0].State != "failure" || !strings.Contains(st[0].Description, "upstream-") {
		t.Fatalf("statuses %+v, want one failure naming the lines the copy could not make", st)
	}

	quiet := newBumpRig(t)
	quiet.mainCopied()
	same := quiet.pullOn("no-change", map[string]string{"README.md": "x\n"})
	if err := quiet.copyPass(); err != nil {
		t.Fatal(err)
	}
	if st := quiet.upstreamStatuses(same); len(st) != 0 || len(quiet.copies) != 0 {
		t.Fatalf("statuses %+v, pods %d; want none for a head with nothing new", st, len(quiet.copies))
	}
}

// The copy runs main's scripts with a login that writes the store, so only the
// factory's own code repository gets one: neither the pull request nor the
// update of another project whose main holds such scripts starts a copy pod.
func TestNoScriptOfAnotherProjectRunsWithTheStoresLogin(t *testing.T) {
	const other = "demo-app/demo-app"
	b := newBumpRig(t)
	b.fj.AddRepo(other, bumpMain())
	b.fj.Grant(other, b.fj.BotUser, "write")
	b.fj.SetBranch(other, "lists", b.fj.Branch(other, "main"))
	head := b.fj.Commit(other, "lists", "a new line", map[string]string{"upstream-files.txt": bumpGosecLine})
	b.fj.AddPull(other, other, "lists", "main", "someone", "a new line")
	if err := b.copyPass(); err != nil {
		t.Fatal(err)
	}
	if st := b.fj.Repo(other).Statuses[head]; len(st) != 0 || len(b.copies) != 0 {
		t.Fatalf("statuses %+v, copy pods %d; want none for another project", st, len(b.copies))
	}

	update := newBumpRig(t)
	update.runner.Code = kernel.Repo{Owner: "sf", Name: "another-code"}
	update.bumpAtMove(bumpUpdated{units: []upkeep.Move{bumpNodeMove}}, bumpMoved)
	if _, err := update.run(); err != nil {
		t.Fatal(err)
	}
	moved, err := update.runner.BumpMove(t.Context(), updateCards(t, update)[0].ID)
	if err != nil || moved.Commit == "" || len(update.copies) != 0 {
		t.Fatalf("the move %+v: %v, copy pods %d; want the move and no copy pod", moved, err, len(update.copies))
	}
}

// An update that changes a copy script does not change the script that runs:
// no gate read the new one yet.
func TestAnUpdatesCopyRunsMainsScripts(t *testing.T) {
	b := newBumpRig(t)
	b.bumpAtMove(bumpUpdated{units: []upkeep.Move{bumpNodeMove}}, bumpUpdated{units: []upkeep.Move{bumpNodeMove},
		files: map[string]string{"upstream-files.txt": bumpNodeLine + "\n", "scripts/upstream-copy": "the update's\n"}})
	if _, err := b.run(); err != nil {
		t.Fatal(err)
	}
	if _, err := b.runner.BumpMove(t.Context(), updateCards(t, b)[0].ID); err != nil {
		t.Fatal(err)
	}
	if len(b.copies) != 1 || b.copies[0]["upstream-copy"] != "main's scripts/upstream-copy\n" || b.copies[0]["upstream-files.txt"] != bumpNodeLine+"\n" {
		t.Fatalf("copies %v, want one of the new line by main's script", b.copies)
	}
}

// Main's own inputs reach the store too: all of them at factoryd's start, which
// fills a store that a rebuild left empty, and again when a push to main changes
// one. A line that the copy could not make is a failed status on main's head.
func TestMainsBuildInputsAreCopiedAtTheStartAndWhenTheyChange(t *testing.T) {
	b := newBumpRig(t)
	pass := func(copies int) {
		t.Helper()
		if err := b.copyPass(); err != nil || len(b.copies) != copies {
			t.Fatalf("after the pass: %v, %d copy pods in all, want %d", err, len(b.copies), copies)
		}
	}
	pass(1)
	if got := b.copies[0]["upstream-files.txt"]; got != "main's upstream-files.txt\n" {
		t.Fatalf("the pod copies by %q, want main's list", got)
	}
	pass(1)
	b.fj.Commit(bumpRepo, "main", "code alone", map[string]string{"main.go": "package main\n"})
	pass(1)
	b.copyLogs, b.copyExit = []string{bumpCopyFailed}, 1
	head := b.fj.Commit(bumpRepo, "main", "a list", map[string]string{"upstream-files.txt": bumpGosecLine})
	pass(2)
	if st := b.upstreamStatuses(head); b.copies[1]["upstream-files.txt"] != bumpGosecLine || len(st) != 1 || st[0].State != "failure" || !strings.Contains(st[0].Description, "upstream-") {
		t.Fatalf("copied %q, statuses %+v; want the new list and one failure that names the line", b.copies[1]["upstream-files.txt"], st)
	}
	pass(2)
}
