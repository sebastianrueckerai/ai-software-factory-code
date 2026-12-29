package session_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
)

// revert_card ends the session of a red main's repair card with the factory's
// revert as its push: the card's branch is main's head with the merge reverted,
// and the card goes on to its gates with it.
func TestRevertCardEndsTheSessionWithTheRevertOnTheBranch(t *testing.T) {
	w := newWorldStore(t, worldOpts{fakeGit: true})
	w.fj.Grant(repo, w.fj.BotUser, "write")
	w.fj.Commit(repo, "broke", "Break main", map[string]string{"bad.go": "package bad\n"})
	pr := w.fj.AddPull(repo, "", "broke", "main", w.fj.BotUser, "Break main")
	client := &forge.Forgejo{BaseURL: w.fj.URL, BotUser: w.fj.BotUser, BotPassword: w.fj.BotPassword}
	if err := client.MergePullRequestAsBot(t.Context(), "sf", "ai-software-factory-code", pr.Number, w.fj.Branch(repo, "broke"), forge.Attribution{}, "Break main"); err != nil {
		t.Fatal(err)
	}
	merge := w.fj.Branch(repo, "main")
	w.task(kernel.Task{ID: "t-bad", Kind: "agent", Status: "merged", Objective: "break it", Repository: repo, Track: "direct", Source: kernel.SourceWebhook, IssueNumber: pr.Number, PRNumber: pr.Number})
	if err := w.pg.SetTaskMergeCommit(t.Context(), "t-bad", merge); err != nil {
		t.Fatal(err)
	}
	w.task(kernel.Task{ID: "t1", Kind: "agent", Status: "running", Objective: "repair main", Repository: repo, SHA: merge, Track: "direct", Source: kernel.SourceMainFix})
	res, err := w.drive(activityio.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, func() error {
		ask := cases.AgentAsk{Kind: cases.AskRevert, Card: pr.Number, Reason: "bad.go breaks the build"}
		for range 200 {
			err := w.runner.EscalateSession(t.Context(), "t1", ask)
			if !errors.Is(err, sessionfacts.ErrNoLiveSession) {
				w.moreLog("t1", resultLine(false, "stopped"))
				return err
			}
			time.Sleep(tick)
		}
		return errors.New("no live session took the ask")
	}, "")
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	head := w.fj.Branch(fork, "factory/t1")
	if res.Outcome != activityio.OutcomePushed || head == "" || res.Commit != head {
		t.Fatalf("outcome %s at %q, branch at %q; want the revert pushed", res.Outcome, res.Commit, head)
	}
	if _, ok := w.fj.File(fork, head, "bad.go"); ok || !strings.Contains(w.fj.Message(fork, head), "This reverts commit "+merge) {
		t.Fatalf("the branch holds bad.go (%v), message %q; want the revert of %s", ok, w.fj.Message(fork, head), merge)
	}
}
