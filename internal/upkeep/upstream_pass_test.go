package upkeep_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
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
// one. A line that the copy could not make is a failed status on main's head. It
// rests for 10 minutes, raises an alert at its second failure, and the next good
// copy clears both.
func TestMainsBuildInputsAreCopiedAtTheStartAndWhenTheyChange(t *testing.T) {
	b := newBumpRig(t)
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	b.runner.Clock = func() time.Time { return now }
	var raised [][]chain.RunnerHold
	b.runner.RaiseCopy = func(_ context.Context, holds []chain.RunnerHold, _ bool, _ time.Time) error {
		raised = append(raised, holds)
		return nil
	}
	pass := func(copies int) {
		t.Helper()
		if err := b.runner.CopyMain(t.Context()); err != nil || len(b.copies) != copies {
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
	now = now.Add(9 * time.Minute)
	pass(2)
	if len(raised) != 1 || len(raised[0]) != 0 {
		t.Fatalf("raised %+v; want the first copy's clear alone", raised)
	}
	now = now.Add(time.Minute)
	pass(3)
	if len(raised) != 2 || len(raised[1]) != 1 || !strings.Contains(raised[1][0].Lines[0], bumpGosecURL) {
		t.Fatalf("raised %+v; want an alert that names the line after 10 minutes", raised)
	}
	b.copyLogs, b.copyExit = nil, 0
	now = now.Add(10 * time.Minute)
	pass(4)
	st := b.upstreamStatuses(head)
	if len(raised) != 3 || len(raised[2]) != 0 || st[len(st)-1].State != "success" {
		t.Fatalf("raised %+v, statuses %+v; want the alert and the status cleared", raised, st)
	}
	now = now.Add(time.Hour)
	pass(4)
}

// A copy whose pod fails names no line. It rests as well, so it does not start a
// pod every minute.
func TestACopyOfMainWhosePodFailsRests(t *testing.T) {
	b := newBumpRig(t)
	now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	b.runner.Clock = func() time.Time { return now }
	b.runner.RaiseCopy = func(context.Context, []chain.RunnerHold, bool, time.Time) error { return nil }
	b.copyLogs, b.copyExit = []string{"no room on the disk\n"}, 2
	if err := b.runner.CopyMain(t.Context()); err == nil || !strings.Contains(err.Error(), "no room on the disk") {
		t.Fatalf("the first copy: %v, want its reason", err)
	}
	if err := b.runner.CopyMain(t.Context()); err != nil || len(b.copies) != 1 {
		t.Fatalf("a minute later: %v, %d pods; want a rest", err, len(b.copies))
	}
	now = now.Add(10 * time.Minute)
	if err := b.runner.CopyMain(t.Context()); err == nil || len(b.copies) != 2 {
		t.Fatalf("10 minutes later: %v, %d pods; want the second try", err, len(b.copies))
	}
}

// A roll restarts factoryd between a failed copy and the next good one. The new
// factoryd clears the failed status on main's head all the same.
func TestAGoodCopyOfMainClearsTheStatusOfTheFactorydBefore(t *testing.T) {
	b := newBumpRig(t)
	b.runner.RaiseCopy = func(context.Context, []chain.RunnerHold, bool, time.Time) error { return nil }
	b.copyLogs, b.copyExit = []string{bumpCopyFailed}, 1
	if err := b.runner.CopyMain(t.Context()); err != nil {
		t.Fatal(err)
	}
	head := b.fj.Branch(bumpRepo, "main")
	if st := b.upstreamStatuses(head); len(st) != 1 || st[0].State != "failure" {
		t.Fatalf("statuses %+v, want one failure", st)
	}
	b.copyLogs, b.copyExit = nil, 0
	next := &upkeep.Jobs{Forgejo: b.runner.Forgejo, Upstream: b.runner.Upstream, Code: b.runner.Code, RaiseCopy: b.runner.RaiseCopy}
	if err := next.CopyMain(t.Context()); err != nil {
		t.Fatal(err)
	}
	if st := b.upstreamStatuses(head); st[len(st)-1].State != "success" {
		t.Errorf("statuses %+v, want the last a success", st)
	}
}

// A good copy that could not clear the status or the alert stays due: the next
// pass, a minute later, clears both.
func TestAGoodCopyOfMainThatCouldNotClearIsDueAgain(t *testing.T) {
	for name, tc := range map[string]struct{ statusFails, alertFails int }{
		"the status": {statusFails: 1},
		"the alert":  {alertFails: 1},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBumpRig(t)
			now := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
			b.runner.Clock = func() time.Time { return now }
			head := b.fj.Branch(bumpRepo, "main")
			b.fj.FailTimes("POST /api/v1/repos/"+bumpRepo+"/statuses/"+head, tc.statusFails, http.StatusForbidden, "{}")
			raises := 0
			b.runner.RaiseCopy = func(context.Context, []chain.RunnerHold, bool, time.Time) error {
				raises++
				if raises <= tc.alertFails {
					return errors.New("the alerts do not answer")
				}
				return nil
			}
			if err := b.runner.CopyMain(t.Context()); err == nil {
				t.Fatal("the pass hides that it could not clear")
			}
			for range 2 {
				now = now.Add(time.Minute)
				if err := b.runner.CopyMain(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			st := b.upstreamStatuses(head)
			if len(b.copies) != 2 || raises != 2 || len(st) == 0 || st[len(st)-1].State != "success" {
				t.Errorf("%d copy pods, %d calls of the alert, statuses %+v; want one more copy that clears both, then rest", len(b.copies), raises, st)
			}
		})
	}
}
