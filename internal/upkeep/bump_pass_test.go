package upkeep_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

const (
	bumpNodeLine = "node v24.22.3 node-v24.22.3-linux-x64.tar.xz https://nodejs.org/dist/v24.22.3/node-v24.22.3-linux-x64.tar.xz " +
		"4444444444444444444444444444444444444444444444444444444444444444"
	bumpGosecLine = "gosec v2.30.1 gosec_2.30.1_linux_amd64.tar.gz https://github.com/securego/gosec/releases/download/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz " +
		"5e3f43c2a1e3b2f8b0c6d0e4a2a1b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4\n"
	bumpNodePath  = "/api/packages/upstream/generic/node/v24.22.3/node-v24.22.3-linux-x64.tar.xz"
	bumpGosecPath = "/api/packages/upstream/generic/gosec/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz"
	bumpGosecURL  = "https://github.com/securego/gosec/releases/download/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz"
	bumpCraneURL  = "https://github.com/google/go-containerregistry/releases/download/v0.22.2/go-containerregistry_Linux_x86_64.tar.gz"
)

var (
	bumpNodeMove = upkeep.Move{Group: "node v24.22.2", From: "v24.22.2", To: "v24.22.3"}
	bumpGoMove   = upkeep.Move{Group: "go", From: "1.26.10", To: "1.26.11"}
	bumpMoved    = bumpUpdated{
		files: map[string]string{"upstream-files.txt": bumpNodeLine + "\n", "go.mod": "module m\n\ntoolchain go1.26.11\n"},
		units: []upkeep.Move{bumpNodeMove},
		text:  "Moved:\n- node v24.22.2 → v24.22.3\n\nNot resolved, kept as they were:\n- ghcr.io/cloudnative-pg/postgresql:18.7-system-trixie@sha256:6ebb: GET https://ghcr.io/v2/cloudnative-pg/postgresql/tags/list?n=1000: 429 Too Many Requests\n",
	}
	bumpMovedText = "Moved:\n- node v24.22.2 → v24.22.3\n\nNot resolved, kept as they were:\n- ghcr.io/cloudnative-pg/postgresql:18.7-system-trixie@sha256:6ebb: GET hxxps://ghcr[.]io/v2/cloudnative-pg/postgresql/tags/list?n=1000: 429 Too Many Requests"
	// bumpCopyFailed is what main's scripts print when the store takes neither copy.
	bumpCopyFailed = "upstream-files: " + bumpGosecURL + ": the upload failed\n" +
		"upstream-files: " + bumpCraneURL + ": the upload failed\n" +
		"finding: upstream-files: " + bumpGosecURL + ": the upload failed\n" +
		"finding: upstream-files: " + bumpCraneURL + ": the upload failed\n"
)

// bumpAtMove answers list for the list command alone and move for an apply.
func (b *bumpRig) bumpAtMove(list, move bumpUpdated) {
	b.pod = func(kind string, secret map[string]string) (string, int32) {
		b.mu.Lock()
		defer b.mu.Unlock()
		switch {
		case kind == "copy pod":
			b.copies = append(b.copies, secret)
			return "", 0
		case secret["apply"] == "":
			return bumpUpdateLog(b.t, list), 0
		}
		b.updates = append(b.updates, secret)
		return bumpUpdateLog(b.t, move), 0
	}
}

// updateCards are the project's update cards, oldest first.
func updateCards(t *testing.T, b *bumpRig) []kernel.Task {
	t.Helper()
	cards := slices.DeleteFunc(bumpCards(t, b), func(c kernel.Task) bool { return c.Source != kernel.SourceBump })
	slices.SortFunc(cards, func(a, c kernel.Task) int { return int(a.IssueNumber - c.IssueNumber) })
	return cards
}

func titles(cards []kernel.Task) []string {
	var out []string
	for _, c := range cards {
		title, _, _ := strings.Cut(c.Objective, "\n\n")
		out = append(out, title)
	}
	return out
}

// filedMove is the move of card id's newest bump_filed event.
func filedMove(t *testing.T, b *bumpRig, id string) upkeep.Move {
	t.Helper()
	events := bumpEvents(t, b, id, kernel.EventBumpFiled)
	if len(events) == 0 {
		t.Fatalf("card %s has no bump_filed event", id)
	}
	raw, _ := json.Marshal(events[0].Detail["filed"])
	var f upkeep.BumpFiled
	if err := json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}
	return f.Move
}

func (b *bumpRig) exec(query string, args ...any) {
	b.t.Helper()
	if _, err := b.store.DB().ExecContext(b.t.Context(), query, args...); err != nil {
		b.t.Fatal(err)
	}
}

// The finder files one queued card for each listed unit: no pull request,
// no branch and no apply. The same list again files nothing.
func TestTheFinderFilesACardForEachListedUnitOnce(t *testing.T) {
	list := bumpUpdated{units: []upkeep.Move{bumpGoMove, bumpNodeMove, bumpSlimA}}
	b := newBumpRig(t, list)
	res, err := b.run()
	if err != nil {
		t.Fatal(err)
	}
	note := "filed go 1.26.10 → 1.26.11, node v24.22.2 → v24.22.3, docker.io/library/debian bookworm-slim: a new digest"
	if want := (upkeep.RoutineRunResult{Outcome: "filed", Note: note}); res != want {
		t.Errorf("result %+v, want %+v", res, want)
	}
	cards := updateCards(t, b)
	if want := []string{"Move go from 1.26.10 to 1.26.11", "Move node from v24.22.2 to v24.22.3", "Move docker.io/library/debian bookworm-slim to a new digest"}; !slices.Equal(titles(cards), want) {
		t.Fatalf("cards %q, want %q", titles(cards), want)
	}
	for _, c := range cards {
		if c.Status != "queued" || c.PRNumber != 0 || c.Kind != "agent" || c.Track != policy.TrackDirect || c.Process == "" {
			t.Errorf("card %+v, want a queued agent card of the project's process with no pull request", c)
		}
		if b.fj.Branch(bumpFork, "factory/"+c.ID) != "" {
			t.Errorf("card %s has a branch before its start", c.ID)
		}
	}
	if len(b.updates) != 1 || b.updates[0]["apply"] != "" || len(b.copies) != 0 {
		t.Errorf("update pods %v, %d copies: want the list alone", b.updates, len(b.copies))
	}
	if runs := bumpRuns(t, b); len(runs) != 1 || runs[0].Ended.IsZero() || runs[0].Outcome != "filed" {
		t.Errorf("runs %+v, want one that ended itself", runs)
	}
	res, err = b.runAt(bumpDue.Add(24 * time.Hour))
	if err != nil || res.Outcome != "no change" || res.Note != "no new move" || len(updateCards(t, b)) != 3 {
		t.Errorf("the second run %+v %v, %d cards: want no change and the 3 cards", res, err, len(updateCards(t, b)))
	}
}

// A card's title holds no digest and at most 70 characters, whatever the list
// names.
func TestAMovesTitleIsShortAndNamesNoDigest(t *testing.T) {
	commit := strings.Repeat("be3ad306", 5)
	b := newBumpRig(t, bumpUpdated{units: []upkeep.Move{
		{Group: "bare", From: "sha256:111111111111, sha256:222222222222", To: "sha256:aaaaaaaaaaaa, sha256:bbbbbbbbbbbb"},
		{Group: "hashed", From: "111111111111", To: "33997073eb6d"},
		{Group: "mixed", From: "sha256:8ae84a8fafb7, 1.108.35", To: "sha256:c7ee4285b59c, 1.110.4"},
		{Group: "envoy", From: "v1.39.6-1797429936-" + commit, To: "v1.40.0"},
		{Group: "url", From: "https://example.org/a-1.tgz", To: "https://example.org/a-2.tgz"},
		{Group: "https://github.com/temporalio/helm-charts/releases/download/temporal-1.9.0/temporal-1.9.0.tgz", From: "temporal-1.9.0", To: "temporal-1.10.0"},
		{Group: "many", From: "1.0.0-alpha, 2.0.0-alpha, 3.0.0-alpha", To: "1.0.0-beta, 2.0.0-beta, 3.0.0-beta"},
	}})
	if _, err := b.run(); err != nil {
		t.Fatal(err)
	}
	want := []string{
		"Move bare to 2 new references",
		"Move hashed to 1 new reference",
		"Move mixed from 1.108.35 to 1.110.4",
		"Move envoy from v1.39.6-1797429936 to v1.40.0",
		"Move url to 1 new reference",
		"Move temporal-1.9.0.tgz from temporal-1.9.0 to temporal-1.10.0",
		"Move many from 1.0.0-alpha, 2.0.0-alpha, 3.0.0-alpha to 1.0.0-beta…",
	}
	if got := titles(updateCards(t, b)); !slices.Equal(got, want) {
		t.Errorf("titles %q, want %q", got, want)
	}
}

// failsFor runs the finder night days after the first night while the first
// requests of pattern fail, one for each of units: the run fails and names them
// alone.
func (b *bumpRig) failsFor(night int, pattern string, units ...string) {
	b.t.Helper()
	b.fj.FailTimes(pattern, len(units), http.StatusUnprocessableEntity, `{"message":"refused here"}`)
	_, err := b.runAt(bumpDue.Add(time.Duration(night) * 24 * time.Hour))
	if err == nil {
		b.t.Fatalf("the run ended well, want it to name %q", units)
	}
	if errors.As(err, new(*temporal.ApplicationError)) {
		b.t.Errorf("%v: want an error that the run tries again", err)
	}
	rest, ok := strings.CutPrefix(err.Error(), "the update did everything except for these units: ")
	parts := strings.Split(rest, "; ")
	if !ok || len(parts) != len(units) {
		b.t.Fatalf("the run ended with %v, want the failures of %q", err, units)
	}
	for i, unit := range units {
		if !strings.HasPrefix(parts[i], unit+": ") {
			b.t.Errorf("failure %q, want %s's", parts[i], unit)
		}
	}
}

// A card that cannot be filed stops no other one of its run, which fails with
// the unit's name. The unit is not dropped, so the next run files it.
func TestACardThatFailsStopsNoOther(t *testing.T) {
	b := newBumpRig(t, bumpUpdated{units: []upkeep.Move{bumpGoMove, bumpNodeMove}})
	b.failsFor(0, "POST /api/v1/repos/"+bumpRepo+"/issues", "go")
	if got := titles(updateCards(t, b)); !slices.Equal(got, []string{"Move node from v24.22.2 to v24.22.3"}) {
		t.Fatalf("cards %q, want node's", got)
	}
	if drops := bumpDrops(t, b); len(drops) != 0 {
		t.Errorf("drops %+v, want none", drops)
	}
	if note := b.night(1); note != "filed go 1.26.10 → 1.26.11" {
		t.Errorf("the next run: %q, want go filed", note)
	}
}

// The same for the close of a card and for a second try.
func TestACloseOrASecondTryThatFailsStopsNoOther(t *testing.T) {
	both := bumpUpdated{units: []upkeep.Move{bumpGoMove, bumpNodeMove}}
	b := newBumpRig(t, both, bumpUpdated{})
	b.night(0)
	b.failsFor(1, "PATCH /api/v1/repos/"+bumpRepo+"/issues/{n}", "go")
	if is := b.fj.Issue(bumpRepo, cardOf(t, b, bumpNodeMove.Group).IssueNumber); is.State != "closed" {
		t.Errorf("node's issue is %s, want it closed", is.State)
	}

	b = newBumpRig(t, bumpUpdated{units: []upkeep.Move{bumpGoMove, bumpNodeMove, bumpSlimA}}, both)
	b.night(0)
	slim := cardOf(t, b, bumpSlimA.Group)
	b.drop(cardOf(t, b, "go").ID, 41, "test")
	b.drop(cardOf(t, b, bumpNodeMove.Group).ID, 42, "test")
	b.exec(`UPDATE bump_drops SET dropped_at = now() - interval '9 days' WHERE grp = 'go'`)
	b.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, slim.ID)
	b.exec(`INSERT INTO events (repository, task_id, kind, actor, via, detail, at) VALUES ($1, $2, $3, 'factory', 'factoryd', '{}', now() + interval '1 second')`, bumpRepo, slim.ID, kernel.EventPullRequestMerged)
	b.failsFor(1, "POST /api/v1/repos/"+bumpRepo+"/issues", "go")
	if got := titles(updateCards(t, b)); len(got) != 4 || got[3] != "Move node from v24.22.2 to v24.22.3" {
		t.Errorf("cards %q, want node's second try as the newest", got)
	}
}

// A newer version whose lookup fails stops no other card either, and the run
// fails as that lookup did: for good where no retry helps, and as held where a
// part's move pauses the factory, whose end the run waits for.
func TestARunFailsAsItsCardDid(t *testing.T) {
	next := upkeep.Move{Group: bumpNodeMove.Group, From: "v24.22.2", To: "v24.22.4"}
	for kind, paused := range map[string]bool{activityio.TerminalErrType: false, activityio.PauseHeldErrType: true} {
		b := newBumpRig(t)
		b.bumpAtMove(bumpUpdated{units: []upkeep.Move{bumpNodeMove}}, bumpMoved)
		if _, err := b.run(); err != nil {
			t.Fatal(err)
		}
		b.inReview(0)
		b.bumpAtMove(bumpUpdated{units: []upkeep.Move{next, bumpGoMove}}, bumpUpdated{units: []upkeep.Move{next}, files: map[string]string{"../out": "x"}})
		pods := 0
		b.runner.Upstream.Begin = func(context.Context, string, kube.PodNeed) (string, func(), string, error) {
			if pods++; pods > 1 && paused {
				return "", nil, "waits for the move of a part", nil
			}
			return "", func() {}, "", nil
		}
		var suite testsuite.WorkflowTestSuite
		env := suite.NewTestWorkflowEnvironment()
		env.SetTestTimeout(time.Minute)
		upkeep.Register(env, b.runner)
		env.ExecuteWorkflow(func(ctx workflow.Context) error {
			ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Hour, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
			return workflow.ExecuteActivity(ctx, upkeep.ActivityRoutineRun, activityio.RoutineRunInput{Project: bumpProject, Routine: "weekly-bump", Trigger: "cron", Due: bumpDue.Add(24 * time.Hour)}).Get(ctx, nil)
		})
		err := env.GetWorkflowError()
		var app *temporal.ApplicationError
		if !errors.As(err, &app) || app.Type() != kind || !app.NonRetryable() || !strings.HasPrefix(app.Message(), "the update did everything except for these units: node: ") {
			t.Errorf("the run ended with %v, want a failure of node's kind %s", err, kind)
		}
		if got := titles(updateCards(t, b)); !slices.Equal(got, []string{"Move node from v24.22.2 to v24.22.3", "Move go from 1.26.10 to 1.26.11"}) {
			t.Errorf("%s: cards %q, want go's beside node's", kind, got)
		}
	}
}

var (
	bumpGoNext = upkeep.Move{Group: "go", From: "1.26.10", To: "1.26.12"}
	bumpSlimA  = upkeep.Move{Group: "docker.io/library/debian:bookworm-slim", From: "bookworm-slim", To: "bookworm-slim@aaaaaaaaaaaa"}
	bumpSlimB  = upkeep.Move{Group: "docker.io/library/debian:bookworm-slim", From: "bookworm-slim", To: "bookworm-slim@bbbbbbbbbbbb"}
)

// A queued card goes to a newer listed version in place, and closes when
// the list no longer names its unit, with its move left to a later run.
func TestAQueuedCardFollowsTheList(t *testing.T) {
	b := newBumpRig(t, bumpUpdated{units: []upkeep.Move{bumpGoMove}}, bumpUpdated{units: []upkeep.Move{bumpGoNext}},
		bumpUpdated{units: []upkeep.Move{{Group: "go", From: "1.26.10", To: "1.26.12", Why: "go mod tidy: exit status 1"}}}, bumpUpdated{})
	if _, err := b.run(); err != nil {
		t.Fatal(err)
	}
	first := updateCards(t, b)[0]
	res, err := b.runAt(bumpDue.Add(24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	cards := updateCards(t, b)
	if res.Note != "moved open cards to go 1.26.10 → 1.26.12" || len(cards) != 1 || cards[0].ID != first.ID || titles(cards)[0] != "Move go from 1.26.10 to 1.26.12" ||
		filedMove(t, b, first.ID) != bumpGoNext {
		t.Fatalf("note %q, cards %q, move %+v: want the same card at 1.26.12", res.Note, titles(cards), filedMove(t, b, first.ID))
	}
	if is := b.fj.Issue(bumpRepo, first.IssueNumber); is.Title != "Move go from 1.26.10 to 1.26.12" || !strings.Contains(is.Body, "from 1.26.10 to 1.26.12") {
		t.Errorf("issue %+v, want the new version", is)
	}
	// a move the list could not make this time keeps its card
	if _, err := b.runAt(bumpDue.Add(48 * time.Hour)); err != nil || b.fj.Issue(bumpRepo, first.IssueNumber).State == "closed" {
		t.Errorf("%v: a unit listed as failed closed its card", err)
	}
	res, err = b.runAt(bumpDue.Add(72 * time.Hour))
	if err != nil || b.fj.Issue(bumpRepo, first.IssueNumber).State != "closed" || !strings.HasPrefix(res.Note, "closed, since the list names their unit no more: ") {
		t.Fatalf("result %+v %v: want the card of the unlisted unit closed", res, err)
	}
	if err := b.runner.BumpDrop(t.Context(), first.ID, true); err != nil {
		t.Fatal(err)
	}
	if drops := bumpDrops(t, b); len(drops) != 0 {
		t.Errorf("drops %+v, want none: the unit has no move, which is no fault of the version", drops)
	}
}

func bumpDrops(t *testing.T, b *bumpRig) []upkeep.BumpDrop {
	t.Helper()
	drops, err := b.store.BumpDrops(t.Context(), bumpProject, "weekly-bump")
	if err != nil {
		t.Fatal(err)
	}
	return drops
}

// inReview starts the one update card of b by its move to node v24.22.3 and
// opens its pull request, as its run does, with attempts sessions behind it.
func (b *bumpRig) inReview(attempts int) (kernel.Task, *forgetest.Issue) {
	b.t.Helper()
	card := updateCards(b.t, b)[0]
	b.exec(`UPDATE tasks SET status = 'running', admitted_at = now() WHERE id = $1`, card.ID)
	moved, err := b.runner.BumpMove(b.t.Context(), card.ID)
	if err != nil || moved.Commit == "" {
		b.t.Fatalf("the move %+v: %v", moved, err)
	}
	pr := b.fj.AddPull(bumpRepo, bumpFork, "factory/"+card.ID, "main", b.fj.BotUser, "Move node from v24.22.2 to v24.22.3")
	b.exec(`UPDATE tasks SET status = 'in-review', pr_number = $2, attempts = $3 WHERE id = $1`, card.ID, pr.Number, attempts)
	return updateCards(b.t, b)[0], pr
}

// A card in review no session worked on takes a newer version as one more
// commit on its pull request; one a session worked on stays as it is.
func TestACardInReviewTakesANewerVersionBeforeItsFirstSession(t *testing.T) {
	next := upkeep.Move{Group: "node v24.22.2", From: "v24.22.2", To: "v24.22.4"}
	for attempts, want := range []string{"v24.22.4\n", "v24.22.3\n"} {
		t.Run(n2s(attempts)+" sessions", func(t *testing.T) {
			b := newBumpRig(t)
			step := func(m upkeep.Move) {
				b.bumpAtMove(bumpUpdated{units: []upkeep.Move{m}}, bumpUpdated{units: []upkeep.Move{m}, files: map[string]string{"web/node": m.To + "\n"}, text: "Moved node to " + m.To})
			}
			step(bumpNodeMove)
			if _, err := b.run(); err != nil {
				t.Fatal(err)
			}
			card, pr := b.inReview(attempts)
			head := b.fj.Branch(bumpFork, "factory/"+card.ID)
			step(next)
			if _, err := b.runAt(bumpDue.Add(24 * time.Hour)); err != nil {
				t.Fatal(err)
			}
			now := b.fj.Branch(bumpFork, "factory/"+card.ID)
			got, _ := b.fj.File(bumpFork, "factory/"+card.ID, "web/node")
			if cards := updateCards(t, b); got != want || len(cards) != 1 || cards[0].ID != card.ID || cards[0].PRNumber != pr.Number || pr.State == "closed" || (now != head) != (attempts == 0) {
				t.Errorf("the branch holds %q, moved %v, cards %q, pull request %s; want %q on the same open pull request", got, now != head, titles(cards), pr.State, want)
			}
			if attempts == 0 && (pr.Title != "Move node from v24.22.2 to v24.22.4" || filedMove(t, b, card.ID) != next) {
				t.Errorf("pull request %q, move %+v, want v24.22.4 on both", pr.Title, filedMove(t, b, card.ID))
			}
			if attempts == 0 && filedHead(t, b, card.ID) != now {
				t.Errorf("the card records the move's commit %q, want the branch's %q", filedHead(t, b, card.ID), now)
			}
			if attempts == 1 && filedMove(t, b, card.ID) != bumpNodeMove {
				t.Errorf("move %+v, want the one the session works on", filedMove(t, b, card.ID))
			}
		})
	}
}

// A branch that holds more than the factory's own move takes no newer version:
// the commit on top would pass the foreign change off as the factory's. That holds
// for a push before the pass and for one just before the commit. The commit of an
// earlier try that recorded nothing is the factory's own: the pass records it and
// makes no second one, unless it holds more than the move.
func TestANewerVersionGoesOnTheFactorysOwnMoveAlone(t *testing.T) {
	next := upkeep.Move{Group: "node v24.22.2", From: "v24.22.2", To: "v24.22.4"}
	const pin, foreign = "web/node", "web/app.ts"
	for name, tc := range map[string]struct {
		pushed, late map[string]string // on the branch, before the pass and before its commit
		recorded     bool
	}{
		"a push before the pass":            {pushed: map[string]string{foreign: "changed\n"}},
		"a push just before the commit":     {late: map[string]string{foreign: "changed\n"}},
		"the commit of an earlier try":      {pushed: map[string]string{pin: "v24.22.4\n"}, recorded: true},
		"such a commit with a foreign file": {pushed: map[string]string{pin: "v24.22.4\n", foreign: "changed\n"}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBumpRig(t)
			list := func(m upkeep.Move) {
				b.bumpAtMove(bumpUpdated{units: []upkeep.Move{m}}, bumpUpdated{units: []upkeep.Move{m}, files: map[string]string{pin: m.To + "\n"}, text: "Moved node to " + m.To})
			}
			list(bumpNodeMove)
			if _, err := b.run(); err != nil {
				t.Fatal(err)
			}
			card, _ := b.inReview(0)
			branch, head, move := "factory/"+card.ID, filedHead(t, b, card.ID), bumpNodeMove
			if tc.pushed != nil {
				pushed := b.fj.Commit(bumpFork, branch, "a push", tc.pushed)
				if tc.recorded {
					head, move = pushed, next
				}
			}
			var commits int
			b.fj.Before("POST /api/v1/repos/"+bumpFork+"/contents", func(int) {
				if commits++; tc.late != nil {
					b.fj.Commit(bumpFork, branch, "a push", tc.late)
				}
			})
			list(next)
			if _, err := b.runAt(bumpDue.Add(24 * time.Hour)); err != nil {
				t.Fatal(err)
			}
			if filedHead(t, b, card.ID) != head || filedMove(t, b, card.ID) != move || (commits > 0) != (tc.late != nil) {
				t.Errorf("the card records %s of %+v after %d commits, want %s of %+v", filedHead(t, b, card.ID), filedMove(t, b, card.ID), commits, head, move)
			}
		})
	}
}

// A dropped version gets no card, and the next one does; a digest is a
// version of its own.
func TestADroppedVersionGetsNoCardAndTheNextOneDoes(t *testing.T) {
	for name, c := range map[string]struct{ dropped, next upkeep.Move }{"version": {bumpGoMove, bumpGoNext}, "digest": {bumpSlimA, bumpSlimB}} {
		t.Run(name, func(t *testing.T) {
			b := newBumpRig(t, bumpUpdated{units: []upkeep.Move{c.dropped}}, bumpUpdated{units: []upkeep.Move{c.next}})
			b.exec(`INSERT INTO bump_drops (project, routine, grp, version, from_version, run, pr, checks, dropped_at) VALUES ($1, 'weekly-bump', $2, $3, $4, 3, 41, '[]', now())`,
				bumpProject, c.dropped.Group, c.dropped.To, c.dropped.From)
			if res, err := b.run(); err != nil || res.Outcome != "no change" || len(updateCards(t, b)) != 0 {
				t.Fatalf("result %+v %v, cards %q: want no card for the dropped version", res, err, titles(updateCards(t, b)))
			}
			if _, err := b.runAt(bumpDue.Add(24 * time.Hour)); err != nil || len(updateCards(t, b)) != 1 {
				t.Errorf("%v, cards %q: want one for the next version", err, titles(updateCards(t, b)))
			}
		})
	}
}

// The scan's units come first: their cards carry priority 2 and what the
// scan found, a queued one is raised, and the nightly run lowers none.
func TestTheScansUnitsComeFirst(t *testing.T) {
	b := newBumpRig(t, bumpUpdated{units: []upkeep.Move{bumpNodeMove, bumpGoMove}}, bumpUpdated{units: []upkeep.Move{bumpNodeMove, bumpGoMove, bumpSlimA}})
	if _, err := b.run(); err != nil {
		t.Fatal(err)
	}
	found := "The daily scan of main abc found:\n- GO-2026-1 in Go stdlib 1.26.10"
	if _, err := b.runner.RoutineRun(t.Context(), activityio.RoutineRunInput{Project: bumpProject, Routine: "weekly-bump", Trigger: upkeep.TriggerScan, Due: bumpDue.Add(time.Hour),
		Units: []string{"go", bumpSlimA.Group}, Found: found}); err != nil {
		t.Fatal(err)
	}
	if _, err := b.runAt(bumpDue.Add(24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	got := map[string]int{}
	cards := updateCards(t, b)
	for _, c := range cards {
		got[filedMove(t, b, c.ID).Group] = c.Priority
	}
	if want := map[string]int{"node v24.22.2": 0, "go": 2, bumpSlimA.Group: 2}; !maps.Equal(got, want) {
		t.Errorf("priorities %v, want %v", got, want)
	}
	if len(cards) == 3 && !strings.Contains(cards[2].Objective, found+"\n\nA unit is a set") {
		t.Errorf("card %q, want what the scan found first", cards[2].Objective)
	}
}

// Where the list names no older version, a new version waits three days from the
// first run that listed it: it files no card, no open card moves to it, and the
// note and Monday's report name it with its day. The runs of three nights later
// may come minutes earlier. A newer version starts its own three days.
func TestANewVersionWaitsThreeDays(t *testing.T) {
	b := newBumpRig(t, bumpUpdated{units: []upkeep.Move{bumpGoMove}}, bumpUpdated{units: []upkeep.Move{bumpGoMove}}, bumpUpdated{units: []upkeep.Move{bumpGoNext}})
	b.runner.Seen = upkeep.SeenVersions{DB: b.store.DB()}
	seenAgo := func(version string, ago time.Duration) (waits string) {
		t.Helper()
		first := time.Now().Add(-ago).Truncate(time.Second)
		b.exec(`UPDATE update_seen SET first_seen = $3 WHERE project = $1 AND unit = 'go' AND version = $2`, bumpProject, version, first)
		return first.Add(3 * 24 * time.Hour).UTC().Format(time.RFC3339)
	}
	if res, err := b.run(); err != nil || res.Outcome != "no change" || len(updateCards(t, b)) != 0 {
		t.Fatalf("the first sight: %+v, %v with %d cards; want none", res, err, len(updateCards(t, b)))
	}
	until := seenAgo("1.26.11", 2*24*time.Hour)
	why := "go 1.26.10 → 1.26.11 (a new version waits 3 days, this one until " + until + ")"
	res, err := b.runAt(bumpDue.Add(5 * 24 * time.Hour)) // a Monday
	if err != nil || res.Outcome != "reported" || res.Note != "no new move; not started yet: "+why || len(updateCards(t, b)) != 0 {
		t.Fatalf("after two days: %+v, %v; want the note to say %q", res, err, why)
	}
	ran, err := b.store.QueryEvents(t.Context(), `SELECT `+factoryd.EventColumns+` FROM events WHERE kind = $1 ORDER BY id DESC LIMIT 1`, kernel.EventRoutineRan)
	if err != nil || len(ran) != 1 {
		t.Fatal(ran, err)
	}
	if poke, _ := ran[0].Detail["poke"].(string); !strings.HasSuffix(poke, "- go 1.26.10 → 1.26.11: a new version waits 3 days, this one until "+until) {
		t.Errorf("Monday told %q", poke)
	}

	b.mu.Lock()
	b.results = []bumpUpdated{{units: []upkeep.Move{bumpGoMove}}, {units: []upkeep.Move{bumpGoNext}}}
	b.mu.Unlock()
	seenAgo("1.26.11", 3*24*time.Hour-10*time.Minute)
	if res, err := b.runAt(bumpDue.Add(6 * 24 * time.Hour)); err != nil || res.Note != "filed go 1.26.10 → 1.26.11" {
		t.Fatalf("after three days: %+v, %v; want the card", res, err)
	}
	card := updateCards(t, b)[0]
	res, err = b.runAt(bumpDue.Add(7 * 24 * time.Hour))
	if err != nil || !strings.HasPrefix(res.Note, "no new move; not started yet: go 1.26.10 → 1.26.12 (a new version waits 3 days") || filedMove(t, b, card.ID) != bumpGoMove {
		t.Fatalf("a newer version: %+v, %v, the card moves %+v; want it at 1.26.11", res, err, filedMove(t, b, card.ID))
	}

	// at its start the update offers the newer version alone
	b.exec(`UPDATE tasks SET status = 'running', admitted_at = now() WHERE id = $1`, card.ID)
	b.bumpAtMove(bumpUpdated{}, bumpUpdated{units: []upkeep.Move{bumpGoNext}, files: map[string]string{"go.mod": "module m\n\ntoolchain go1.26.12\n"}})
	until = seenAgo("1.26.12", time.Hour)
	moved, err := b.runner.BumpMove(t.Context(), card.ID)
	if want := "go moves nothing now: its maker replaced 1.26.11 by 1.26.12, which waits until " + until + ". The first run after that files a new card"; err != nil || moved.Commit != "" || moved.Current != want {
		t.Fatalf("moved %+v, %v; want %q", moved, err, want)
	}
	seenAgo("1.26.12", 4*24*time.Hour)
	if moved, err := b.runner.BumpMove(t.Context(), card.ID); err != nil || moved.Commit == "" {
		t.Fatalf("moved %+v, %v; want 1.26.12 once it is old enough", moved, err)
	}
}

// While the newest version of a unit is too new, its card moves to the newest one
// that the finder saw three days ago and that the list still offers, by its
// pins, and follows as versions age. The list reads what the finder saw, the
// newest first, main's own last. Once main moved, the versions before it go,
// though the unit has another name.
func TestAUnitMovesToTheNewestVersionThatIsOldEnough(t *testing.T) {
	const day = 24 * time.Hour
	ref := func(v string) string { return "reg/app:" + v + "@sha256:" + v }
	unit := func(main, to, aged string) bumpUpdated {
		name := "reg/app:" + main
		u := bumpUpdated{units: []upkeep.Move{{Group: name, From: main, To: to, Pins: ref(to)}}, main: map[string]string{name: ref(main)}, files: map[string]string{"go.mod": "module " + to + "\n"}}
		if aged != "" {
			u.aged = map[string]upkeep.Move{name: {To: aged, Pins: ref(aged)}}
		}
		return u
	}
	b := newBumpRig(t, bumpUpdated{})
	b.runner.Seen = upkeep.SeenVersions{DB: b.store.DB()}
	night := 0
	var seen, pins []string // what each update pod was given
	next := func(list bumpUpdated) string {
		t.Helper()
		b.exec(`UPDATE update_seen SET first_seen = first_seen - interval '1 day'`)
		b.mu.Lock()
		b.pod = func(kind string, secret map[string]string) (string, int32) {
			seen, pins = append(seen, secret["seen"]), append(pins, secret["pins"])
			return bumpUpdateLog(t, list), 0
		}
		b.mu.Unlock()
		night++
		res, err := b.runAt(bumpDue.Add(time.Duration(night) * day))
		if err != nil {
			t.Fatal(err)
		}
		return res.Note
	}
	old := func(vs ...string) string { // v or v! for one that is old enough
		var rows []string
		for _, v := range vs {
			n, is := strings.CutSuffix(v, "!")
			row := `{"to":"` + n + `","pins":"` + ref(n) + `"`
			if is {
				row += `,"old":true`
			}
			rows = append(rows, row+"}")
		}
		return "[" + strings.Join(rows, ",") + "]"
	}
	// a maker with a release each night: 1.1 is three days old in the fourth
	for _, v := range []string{"1.1", "1.2", "1.3"} {
		if note := next(unit("1.0", v, "")); !strings.HasPrefix(note, "no new move; not started yet: reg/app 1.0 → "+v+" (a new version waits 3 days") {
			t.Fatalf("%s in its first night: %q", v, note)
		}
	}
	if note := next(unit("1.0", "1.4", "1.1")); note != "filed reg/app 1.0 → 1.1" {
		t.Fatalf("the fourth night: %q", note)
	}
	if want := `{"reg/app:1.0":` + old("1.3", "1.2", "1.1!", "1.0!") + `}`; seen[3] != want {
		t.Fatalf("the list read %s, want %s", seen[3], want)
	}
	card := updateCards(t, b)[0]
	if note := next(unit("1.0", "1.5", "1.2")); note != "moved open cards to reg/app 1.0 → 1.2" || filedMove(t, b, card.ID) != (upkeep.Move{Group: "reg/app:1.0", From: "1.0", To: "1.2", Pins: ref("1.2")}) {
		t.Fatalf("the fifth night: %q, %+v", note, filedMove(t, b, card.ID))
	}

	b.exec(`UPDATE tasks SET status = 'running', admitted_at = now() WHERE id = $1`, card.ID)
	seen, pins = nil, nil
	b.pod = func(kind string, secret map[string]string) (string, int32) {
		if kind == "update pod" {
			pins = append(pins, secret["pins"])
			return bumpUpdateLog(t, unit("1.0", "1.2", "")), 0
		}
		return "", 0
	}
	if moved, err := b.runner.BumpMove(t.Context(), card.ID); err != nil || moved.Commit == "" || !slices.Equal(pins, []string{`{"reg/app:1.0":"` + ref("1.2") + `"}`}) {
		t.Fatalf("the card's start: %+v, %v with the pins %q; want 1.2 by its pins", moved, err, pins)
	}

	b.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, card.ID)
	next(unit("1.2", "1.6", "1.3"))
	if cards := updateCards(t, b); len(cards) != 2 || filedMove(t, b, cards[1].ID).To != "1.3" {
		t.Fatalf("after the merge of 1.2 the cards are %q, want one to 1.3", titles(cards))
	}
	next(unit("1.2", "1.6", "1.3"))
	if want := `{"reg/app:1.2":` + old("1.6", "1.5", "1.4!", "1.3!", "1.2!") + `}`; seen[len(seen)-1] != want {
		t.Errorf("the list read %s, want %s", seen[len(seen)-1], want)
	}
}

// A unit that the scan names moves to the version that is old enough when that
// one holds the fix, else to the newest at once. Either way its card holds that
// version's pins: a newer one, too new as well, does not move it, neither the
// next night nor in the next scan, and its start takes those bytes alone.
func TestTheScansCardTakesTheOldestWaitThatHoldsTheFix(t *testing.T) {
	const name = "example.org/lib"
	at := func(v string) upkeep.Move {
		return upkeep.Move{Group: name, From: "v1.0.0", To: v, Pins: name + " " + v}
	}
	for fix, want := range map[string]string{"1.1.0": "v1.1.0", "1.1.1": "v1.2.0"} {
		t.Run(fix, func(t *testing.T) {
			list := func(newest string) bumpUpdated {
				return bumpUpdated{units: []upkeep.Move{at(newest)}, main: map[string]string{name: name + " v1.0.0"}, aged: map[string]upkeep.Move{name: at("v1.1.0")},
					packages: map[string][]upkeep.ScanPackage{name: {{Ecosystem: "Go", Name: name}}}, files: map[string]string{"go.mod": "module x\n"}}
			}
			b := newBumpRig(t, list("v1.2.0"))
			b.runner.Seen = upkeep.SeenVersions{DB: b.store.DB()}
			scan := func(day time.Duration) {
				t.Helper()
				if _, err := b.runner.RoutineRun(t.Context(), activityio.RoutineRunInput{Project: bumpProject, Routine: "weekly-bump", Trigger: upkeep.TriggerScan, Due: bumpDue.Add(day * 24 * time.Hour),
					Units: []string{name}, Needs: map[string][]string{name: {name + " " + fix}}, Found: "a finding"}); err != nil {
					t.Fatal(err)
				}
			}
			scan(0)
			b.mu.Lock()
			b.results = []bumpUpdated{list("v1.3.0")}
			b.mu.Unlock()
			if _, err := b.runAt(bumpDue.Add(24 * time.Hour)); err != nil {
				t.Fatal(err)
			}
			scan(2)
			cards := updateCards(t, b)
			if len(cards) != 1 || filedMove(t, b, cards[0].ID) != at(want) {
				t.Fatalf("cards %q, the first moves %+v; want one at %s", titles(cards), filedMove(t, b, cards[0].ID), want)
			}
			b.exec(`UPDATE tasks SET status = 'running', admitted_at = now() WHERE id = $1`, cards[0].ID)
			if moved, err := b.runner.BumpMove(t.Context(), cards[0].ID); err != nil || moved.Commit == "" {
				t.Fatalf("moved %+v, %v", moved, err)
			}
			if got := b.updates[len(b.updates)-1]["pins"]; got != `{"`+name+`":"`+name+" "+want+`"}` {
				t.Errorf("the card started with the pins %s, want %s", got, want)
			}
		})
	}
}

// A card that an older factoryd filed names no pins, so its version may be a day
// old. Its start reads the list, whose version waits like any other.
func TestACardWithoutPinsStartsOnNoYoungVersion(t *testing.T) {
	b := newBumpRig(t, bumpUpdated{units: []upkeep.Move{bumpGoMove}})
	if _, err := b.run(); err != nil {
		t.Fatal(err)
	}
	card := updateCards(t, b)[0]
	b.runner.Seen = upkeep.SeenVersions{DB: b.store.DB()}
	b.exec(`UPDATE tasks SET status = 'running', admitted_at = now() WHERE id = $1`, card.ID)
	pinned := bumpGoMove
	pinned.Pins = "go 1.26.11 https://go.dev/x@sha256:abc"
	b.bumpAtMove(bumpUpdated{}, bumpUpdated{units: []upkeep.Move{pinned}, main: map[string]string{"go": "go 1.26.10 x@sha256:def"}, files: map[string]string{"go.mod": "module m\n\ntoolchain go1.26.11\n"}})
	if moved, err := b.runner.BumpMove(t.Context(), card.ID); err != nil || moved.Commit != "" || !strings.HasPrefix(moved.Current, "go moves nothing now: its new version 1.26.11 waits until ") {
		t.Fatalf("moved %+v, %v; want the version to wait", moved, err)
	}
	b.exec(`UPDATE update_seen SET first_seen = now() - interval '4 days'`)
	if moved, err := b.runner.BumpMove(t.Context(), card.ID); err != nil || moved.Commit == "" {
		t.Fatalf("moved %+v, %v; want the version once it is old enough", moved, err)
	}
}

// The move of another unit raises a Go library to a version that no run listed.
// The versions of that library that are newer still keep the days that they
// waited, and the older ones go.
func TestALibraryThatAnotherUnitRaisedKeepsItsWait(t *testing.T) {
	b := newBumpRig(t, bumpUpdated{})
	s := upkeep.SeenVersions{DB: b.store.DB()}
	const lib = "example.org/lib"
	start := time.Now().Truncate(time.Second)
	night := func(n int) time.Time { return start.Add(time.Duration(n) * 24 * time.Hour) }
	list := func(n int, main, to string) time.Time {
		t.Helper()
		first, err := s.Listed(t.Context(), bumpProject, upkeep.Move{Group: lib, From: main, To: to, Pins: lib + " " + to}, lib+" "+main, night(n))
		if err != nil {
			t.Fatal(err)
		}
		return first
	}
	list(0, "v1.0.0", "v1.1.0")
	list(1, "v1.0.0", "v1.3.0")
	if first := list(2, "v1.2.0", "v1.4.0"); !first.Equal(night(2)) {
		t.Fatalf("v1.4.0 was seen first at %s, want %s", first, night(2))
	}
	list(3, "v1.2.0", "v1.4.0")
	seen, err := s.Seen(t.Context(), bumpProject, night(4))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range seen[lib] {
		got = append(got, fmt.Sprintf("%s %v", v.To, v.Old))
	}
	if want := []string{"v1.4.0 false", "v1.3.0 true", "v1.2.0 true"}; !slices.Equal(got, want) {
		t.Fatalf("the finder knows %q, want %q", got, want)
	}
}

// A unit that the vulnerability scan asks for does not wait, neither for its
// card nor at the card's start. The other units of the same run do.
func TestTheScansUnitsDoNotWait(t *testing.T) {
	b := newBumpRig(t, bumpUpdated{units: []upkeep.Move{bumpGoMove, bumpSlimA}})
	b.runner.Seen = upkeep.SeenVersions{DB: b.store.DB()}
	if _, err := b.runner.RoutineRun(t.Context(), activityio.RoutineRunInput{Project: bumpProject, Routine: "weekly-bump", Trigger: upkeep.TriggerScan, Due: bumpDue,
		Units: []string{"go"}, Found: "The daily scan of main abc found:\n- GO-2026-1 in Go stdlib 1.26.10"}); err != nil {
		t.Fatal(err)
	}
	cards := updateCards(t, b)
	if len(cards) != 1 || filedMove(t, b, cards[0].ID) != bumpGoMove {
		t.Fatalf("cards %q, want the scan's unit alone", titles(cards))
	}
	b.exec(`UPDATE tasks SET status = 'running', admitted_at = now() WHERE id = $1`, cards[0].ID)
	b.bumpAtMove(bumpUpdated{}, bumpUpdated{units: []upkeep.Move{bumpGoNext}, files: map[string]string{"go.mod": "module m\n\ntoolchain go1.26.12\n"}})
	if moved, err := b.runner.BumpMove(t.Context(), cards[0].ID); err != nil || moved.Commit == "" {
		t.Fatalf("moved %+v, %v; want the newer version at once", moved, err)
	}
}

// A card's start makes its move from the main of that moment, not of its
// filing: the copy into the store, one commit on the card's branch cut from
// that main, and the card's text with what the update printed.
func TestACardsStartMovesTheMainOfThatMoment(t *testing.T) {
	b := newBumpRig(t)
	b.bumpAtMove(bumpUpdated{units: []upkeep.Move{bumpNodeMove}}, bumpMoved)
	if _, err := b.run(); err != nil {
		t.Fatal(err)
	}
	card := updateCards(t, b)[0]
	b.exec(`UPDATE tasks SET status = 'running', admitted_at = now() WHERE id = $1`, card.ID)
	later := b.fj.Commit(bumpRepo, "main", "a later merge", map[string]string{"later.txt": "later\n"})
	moved, err := b.runner.BumpMove(t.Context(), card.ID)
	if err != nil {
		t.Fatal(err)
	}
	branch := "factory/" + card.ID
	for path, want := range map[string]string{"later.txt": "later\n", "upstream-files.txt": bumpMoved.files["upstream-files.txt"], "go.mod": bumpMoved.files["go.mod"], "go.sum": "main's go.sum\n"} {
		if got, ok := b.fj.File(bumpFork, branch, path); !ok || got != want {
			t.Errorf("branch %s: %s = %q, %v, want %q", branch, path, got, ok, want)
		}
	}
	card = updateCards(t, b)[0]
	if moved.Current != "" || moved.Commit != b.fj.Branch(bumpFork, branch) || card.SHA != later || !strings.HasSuffix(card.Objective, bumpMovedText) {
		t.Errorf("moved %+v, base %s, card %q: want the branch's commit on main %s and the update's text", moved, card.SHA, card.Objective, later)
	}
	if head := filedHead(t, b, card.ID); head != moved.Commit {
		t.Errorf("the card records the move's commit %q, want %q", head, moved.Commit)
	}
	if len(b.updates) != 1 || b.updates[0]["names"] != "node v24.22.2\n" || len(b.copies) != 1 || b.copies[0]["upstream-files.txt"] != bumpMoved.files["upstream-files.txt"] ||
		b.copies[0]["go.sum"] != "main's go.sum\n" {
		t.Errorf("update pods %v, copies %v: want the one unit applied and its new pin copied", b.updates, b.copies)
	}
	// a second attempt cuts the branch again
	again, err := b.runner.BumpMove(t.Context(), card.ID)
	if err != nil || again.Commit != b.fj.Branch(bumpFork, branch) {
		t.Errorf("the second attempt %+v %v", again, err)
	}
	if parents, err := b.runner.Forgejo.CommitParents(t.Context(), b.fj.BotUser, bumpProject, again.Commit); err != nil || !slices.Equal(parents, []string{later}) {
		t.Errorf("the second attempt's commit is on %v (%v), want main alone: one commit, not two", parents, err)
	}
	// a main that holds the version leaves nothing to move
	b.bumpAtMove(bumpUpdated{}, bumpUpdated{})
	if at, err := b.runner.BumpMove(t.Context(), card.ID); err != nil || at.Commit != "" || at.Current != "main "+later[:7]+" has nothing left to move for node" {
		t.Errorf("at main's own version %+v %v", at, err)
	}
}

// The move beats from its start, so a factoryd that dies in it is noticed
// within the heartbeat timeout and the next one makes the move again.
func TestTheMoveBeatsFromItsStart(t *testing.T) {
	b := newBumpRig(t, bumpUpdated{units: []upkeep.Move{bumpGoMove}}, bumpUpdated{})
	if _, err := b.run(); err != nil {
		t.Fatal(err)
	}
	env := new(testsuite.WorkflowTestSuite).NewTestActivityEnvironment()
	env.RegisterActivityWithOptions(b.runner.BumpMove, activity.RegisterOptions{Name: taskflow.ActivityBumpMove})
	beats := 0
	env.SetOnActivityHeartbeatListener(func(*activity.Info, converter.EncodedValues) { beats++ })
	if _, err := env.ExecuteActivity(taskflow.ActivityBumpMove, updateCards(t, b)[0].ID); err != nil {
		t.Fatal(err)
	}
	if beats == 0 {
		t.Error("the move recorded no heartbeat")
	}
}

// The toolchain of the structure rules' program moves with Go: it stands
// below .forgejo, and no workflow runs from it.
func TestAMoveMayChangeTheRuleProgram(t *testing.T) {
	const layers = ".forgejo/layers/go.mod"
	b := newBumpRig(t)
	b.bumpAtMove(bumpUpdated{units: []upkeep.Move{bumpGoMove}}, bumpUpdated{units: []upkeep.Move{bumpGoMove}, files: map[string]string{layers: "toolchain go1.26.11\n"}})
	if _, err := b.run(); err != nil {
		t.Fatal(err)
	}
	card := updateCards(t, b)[0]
	if _, err := b.runner.BumpMove(t.Context(), card.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := b.fj.File(bumpFork, "factory/"+card.ID, layers); got != "toolchain go1.26.11\n" {
		t.Errorf("%s = %q, want the move", layers, got)
	}
	b.bumpAtMove(bumpUpdated{}, bumpUpdated{units: []upkeep.Move{bumpGoMove}, files: map[string]string{".forgejo/workflows/ci.yml": "on: push\n"}})
	if _, err := b.runner.BumpMove(t.Context(), card.ID); err == nil || !activityio.IsTerminal(err) || !strings.Contains(err.Error(), "the update changed .forgejo/workflows/ci.yml under .forgejo/") {
		t.Errorf("a changed workflow: %v, want it refused for good", err)
	}
}

// A move whose new pin the store lacks after the copy is not made: the
// update runs again with the pin refused, and the card's end names it.
func TestAMoveWhoseCopyTheStoreLacksIsNotMade(t *testing.T) {
	gosec := upkeep.Move{Group: "gosec v2.30.0", From: "v2.30.0", To: "v2.30.1"}
	b := newBumpRig(t, bumpUpdated{units: []upkeep.Move{gosec}}, bumpUpdated{units: []upkeep.Move{gosec}, files: map[string]string{"upstream-files.txt": bumpGosecLine}}, bumpUpdated{})
	b.copyLogs = []string{bumpCopyFailed}
	b.fj.Fail("HEAD "+bumpGosecPath, http.StatusNotFound, "")
	if _, err := b.run(); err != nil {
		t.Fatal(err)
	}
	card := updateCards(t, b)[0]
	_, err := b.runner.BumpMove(t.Context(), card.ID)
	if err == nil || !activityio.IsTerminal(err) || !strings.Contains(err.Error(), "The store lacks these new pins after the copy, so their units stay: gosec/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz (the copy before the pull request did not make it)") {
		t.Errorf("the move: %v, want a terminal error naming the pin", err)
	}
	refused := []string{"{}", "{}", `{"gosec/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz":"the copy before the pull request did not make it"}`}
	if got := bumpField(b.updates, "refused"); !slices.Equal(got, refused) {
		t.Errorf("refused %q, want %q", got, refused)
	}
	if b.fj.Branch(bumpFork, "factory/"+card.ID) != "" {
		t.Error("the card has a branch without a move")
	}
}

// An end drops the move only for a cause of its own: neither a step's error
// after sessions, nor a close the factory marked as another cause's.
func TestOnlyAnEndOfTheMovesOwnDropsIt(t *testing.T) {
	red := []activityio.FailedCheck{{Name: "pr / test (pull_request)", Tail: "--- FAIL: TestX"}}
	const kept = "the policy keeps a human on that change"
	for _, c := range []struct {
		name  string
		own   bool
		close *factoryd.UpdateClose
		want  []string
	}{
		{"the card closed", true, nil, []string{""}},
		{"a step failed after two sessions", false, nil, nil},
		{"closed for a cause outside the card", true, &factoryd.UpdateClose{Again: true}, nil},
		{"closed on the policy's class", true, &factoryd.UpdateClose{Why: kept}, []string{kept}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newBumpRig(t, bumpUpdated{units: []upkeep.Move{bumpGoMove}})
			if _, err := b.run(); err != nil {
				t.Fatal(err)
			}
			card := updateCards(t, b)[0]
			b.exec(`UPDATE tasks SET attempts = 2, pr_number = 41 WHERE id = $1`, card.ID)
			for range 2 {
				if err := b.runner.BumpRed(t.Context(), card.ID, red); err != nil {
					t.Fatal(err)
				}
			}
			if n := len(bumpEvents(t, b, card.ID, kernel.EventBumpRed)); n != 1 {
				t.Errorf("%d bump_red events, want one", n)
			}
			if c.close != nil {
				if err := factoryd.CloseUpdateCard(t.Context(), b.store, b.runner.Forgejo, b.runner.Timeline, card, "Closed.", *c.close); err != nil {
					t.Fatal(err)
				}
			}
			if err := b.runner.BumpDrop(t.Context(), card.ID, c.own); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, d := range bumpDrops(t, b) {
				got = append(got, d.Why)
				if d.Move != bumpGoMove || d.PR != 41 || !slices.Equal(d.Checks, red) {
					t.Errorf("drop %+v, want the move, its pull request and its checks", d)
				}
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("drops %q, want %q", got, c.want)
			}
		})
	}
}

// A night in which a unit's registry does not answer is no night without a
// newer version: the queued card stays with its priority, and a card that
// starts then is neither done nor dropped.
func TestAFailedLookupIsNoMissingMove(t *testing.T) {
	down := upkeep.Move{Group: "go", From: "1.26.10", Why: "GET https://go.dev/dl/: 503 Service Unavailable"}
	b := newBumpRig(t, bumpUpdated{units: []upkeep.Move{bumpGoMove}}, bumpUpdated{units: []upkeep.Move{down, bumpNodeMove}})
	if _, err := b.runner.RoutineRun(t.Context(), activityio.RoutineRunInput{Project: bumpProject, Routine: "weekly-bump", Trigger: upkeep.TriggerScan, Due: bumpDue, Units: []string{"go"}, Found: "found"}); err != nil {
		t.Fatal(err)
	}
	card := updateCards(t, b)[0]
	res, err := b.runAt(bumpDue.Add(24 * time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	now := updateCards(t, b)[0]
	if now.ID != card.ID || now.Priority != 2 || now.Objective != card.Objective || b.fj.Issue(bumpRepo, card.IssueNumber).State == "closed" ||
		!strings.HasSuffix(res.Note, "not tried: go 1.26.10 (GET https://go.dev/dl/: 503 Service Unavailable)") {
		t.Errorf("card %+v, note %q: want the card as it was and the failed lookup named", now, res.Note)
	}
	b.exec(`UPDATE tasks SET status = 'running', admitted_at = now() WHERE id = $1`, card.ID)
	if moved, err := b.runner.BumpMove(t.Context(), card.ID); err == nil || !activityio.IsTerminal(err) || !strings.Contains(err.Error(), "The update could not move go 1.26.10: GET https://go.dev/dl/: 503") {
		t.Errorf("the start %+v %v, want the failed lookup as its error", moved, err)
	}
	// the list saw the move and the apply's own lookup did not
	b.bumpAtMove(bumpUpdated{}, bumpUpdated{units: []upkeep.Move{bumpGoMove}})
	if moved, err := b.runner.BumpMove(t.Context(), card.ID); err == nil || !strings.Contains(err.Error(), "the apply command changed no file") {
		t.Errorf("an apply that changed nothing %+v %v, want an error", moved, err)
	}
}

// A run acts on the card as it stands, not as it stood before the run's long
// lookups: one admitted since keeps its card.
func TestTheFinderLeavesACardThatStartedMeanwhile(t *testing.T) {
	b := newBumpRig(t, bumpUpdated{units: []upkeep.Move{bumpNodeMove, bumpGoMove}})
	if _, err := b.run(); err != nil {
		t.Fatal(err)
	}
	b.bumpAtMove(bumpUpdated{}, bumpUpdated{units: []upkeep.Move{bumpNodeMove}, files: map[string]string{"web/node": "v24.22.3"}})
	card, _ := b.inReview(0)
	var other kernel.Task
	for _, c := range updateCards(t, b) {
		if c.ID != card.ID {
			other = c
		}
	}
	next := upkeep.Move{Group: "node v24.22.2", From: "v24.22.2", To: "v24.22.4"}
	b.pod = func(kind string, secret map[string]string) (string, int32) {
		if kind == "update pod" && secret["apply"] != "" {
			b.exec(`UPDATE tasks SET admitted_at = now() WHERE id = $1`, other.ID)
		}
		if kind == "copy pod" {
			return "", 0
		}
		return bumpUpdateLog(t, bumpUpdated{units: []upkeep.Move{next}, files: map[string]string{"web/node": next.To}}), 0
	}
	if _, err := b.runAt(bumpDue.Add(24 * time.Hour)); err != nil {
		t.Fatal(err)
	}
	if is := b.fj.Issue(bumpRepo, other.IssueNumber); is.State == "closed" {
		t.Error("the card that started during the lookup was closed as unlisted")
	}
}

// Monday's scheduled run reports the units that stay at their version, each
// with why; another day's sends nothing. The two drops lie too far
// apart for a joint card.
func TestMondaysRunReportsTheUnitsThatStay(t *testing.T) {
	kept := upkeep.Move{Group: "golang.org/x/net", From: "v0.63.0", To: "v0.65.0", Why: "go mod tidy: exit status 1"}
	b := newBumpRig(t, bumpUpdated{units: []upkeep.Move{bumpGoMove, bumpNodeMove, kept}})
	b.exec(`INSERT INTO bump_drops (project, routine, grp, version, from_version, run, pr, checks, dropped_at) VALUES ($1, 'weekly-bump', 'go', '1.26.11', '1.26.10', 3, 41, '[{"Name":"test","Tail":"x"}]', now() - interval '8 days')`, bumpProject)
	b.exec(`INSERT INTO bump_drops (project, routine, grp, version, from_version, run, pr, checks, why, dropped_at) VALUES ($1, 'weekly-bump', 'node v24.22.2', 'v24.22.3', 'v24.22.2', 4, 42, '[]', 'the policy keeps a human on that change', now())`, bumpProject)
	monday := bumpDue.Add(5 * 24 * time.Hour)
	res, err := b.runAt(monday)
	if err != nil || res.Outcome != "reported" {
		t.Fatalf("Monday's run %+v %v, want it reported", res, err)
	}
	if res, err := b.runAt(monday.Add(24 * time.Hour)); err != nil || res.Outcome != "no change" {
		t.Fatalf("Tuesday's run %+v %v, want no change", res, err)
	}
	ran, err := b.store.QueryEvents(t.Context(), `SELECT `+factoryd.EventColumns+` FROM events WHERE kind = $1 ORDER BY id`, kernel.EventRoutineRan)
	if err != nil || len(ran) != 2 {
		t.Fatalf("%d routine_ran events (%v), want two", len(ran), err)
	}
	want := "Nothing for you. Update the fixed versions of outside software every week: the units that stay at their version. A unit is a set of pinned versions that move together.\n\n" +
		"Tried, and main keeps the old version. The update tries a version at most twice, then it waits for the next one:\n- go 1.26.10 → 1.26.11: it failed the checks \"test\" in pull request #41\n" +
		"- node v24.22.2 → v24.22.3: the policy keeps a human on that change, so pull request #42 closed\n\n" +
		"The update could not make these moves. It tries them again each run:\n- golang.org/x/net v0.63.0 → v0.65.0: go mod tidy: exit status 1"
	if ran[0].Detail["poke"] != want || ran[1].Detail["poke"] != nil {
		t.Errorf("Monday told %q, Tuesday %v; want %q and nothing", ran[0].Detail["poke"], ran[1].Detail["poke"], want)
	}
}

// bumpHeld are three held lines behind their newest.
var bumpHeld = []upkeep.Move{{Group: "ghcr.io/fluxcd/source-controller", From: "v1.9.5", To: "v1.10.3"}, {Group: "tofu", From: "v1.12.6", To: "v1.13.11"},
	{Group: "flux", From: "v2.9.5", To: "v2.10.0"}}

// bumpHeldCards are the code project's human cards.
func bumpHeldCards(t *testing.T, b *bumpRig) []kernel.Task {
	t.Helper()
	var out []kernel.Task
	for _, c := range bumpCards(t, b) {
		if c.Kind == "human" {
			out = append(out, c)
		}
	}
	return out
}

// A unit whose move the list could not make files nothing: the run's note
// names the move with why it stays.
func TestAUnitTheListKeptFilesNoCardAndTheNoteSaysWhy(t *testing.T) {
	kept := upkeep.Move{Group: "golang.org/x/net", From: "v0.63.0", To: "v0.65.0", Why: "go mod tidy: exit status 1: lookup storage.googleapis.com: server misbehaving"}
	b := newBumpRig(t, bumpUpdated{units: []upkeep.Move{kept}})
	res, err := b.run()
	if err != nil {
		t.Fatal(err)
	}
	if want := "no new move; not tried: golang.org/x/net v0.63.0 → v0.65.0 (go mod tidy: exit status 1: lookup storage.googleapis.com: server misbehaving)"; res.Note != want || len(updateCards(t, b)) != 0 {
		t.Errorf("result %+v, cards %q: want no card and the note %q", res, titles(updateCards(t, b)), want)
	}
}

// An update whose list names held lines behind files one human card that
// names them, then none until 60 days after that card's filing; an update
// with none behind files none.
func TestTheUpdateFilesTheHeldCardAtMostEvery60Days(t *testing.T) {
	b := newBumpRig(t, bumpUpdated{})
	if _, err := b.run(); err != nil {
		t.Fatal(err)
	}
	if cards := bumpHeldCards(t, b); len(cards) != 0 {
		t.Fatalf("nothing behind: %d human cards, want none", len(cards))
	}

	for _, c := range []struct {
		age  int
		want int
	}{{59, 1}, {61, 2}} {
		t.Run(fmt.Sprintf("%d days", c.age), func(t *testing.T) {
			b := newBumpRig(t, bumpUpdated{held: bumpHeld})
			if _, err := b.run(); err != nil {
				t.Fatal(err)
			}
			cards := bumpHeldCards(t, b)
			if len(cards) != 1 {
				t.Fatalf("%d human cards after the first run, want one", len(cards))
			}
			card := cards[0]
			for _, want := range []string{"Start the update round for 3 lines the update holds",
				"- ghcr.io/fluxcd/source-controller held at v1.9.5, newest v1.10.3\n- tofu held at v1.12.6, newest v1.13.11\n- flux held at v2.9.5, newest v2.10.0\n",
				"Start the update round with a local agent on the machine that runs the factory (skill `update-round`)"} {
				if !strings.Contains(card.Objective, want) {
					t.Errorf("card %s's objective %q lacks %q", card.ID, card.Objective, want)
				}
			}
			if card.Source != kernel.SourceRoutine || kernel.Final(card.Status) {
				t.Errorf("card %s: source %s, status %s; want a routine's card that waits", card.ID, card.Source, card.Status)
			}
			if _, err := b.store.DB().ExecContext(t.Context(), `UPDATE tasks SET status = 'done', finished_at = now(), created_at = now() - make_interval(days => $2) WHERE id = $1`,
				card.ID, c.age); err != nil {
				t.Fatal(err)
			}
			if _, err := b.runAt(bumpDue.Add(7 * 24 * time.Hour)); err != nil {
				t.Fatal(err)
			}
			if got := len(bumpHeldCards(t, b)); got != c.want {
				t.Errorf("a done card %d days old: %d human cards, want %d", c.age, got, c.want)
			}
		})
	}
}

// filedHead is the commit of the factory's move that card id records, which the
// policy gate holds its pull request to.
func filedHead(t *testing.T, b *bumpRig, id string) string {
	t.Helper()
	filed, err := b.store.TaskEventsOfKind(t.Context(), id, kernel.EventBumpFiled, 1)
	if err != nil || len(filed) != 1 {
		t.Fatalf("the filed move: %v, %v", filed, err)
	}
	card, _ := filed[0].Detail["filed"].(map[string]any)
	head, _ := card["Head"].(string)
	return head
}

// drop ends update card id as the run of a card that did not pass does, with
// the failed check and pull request pr.
func (b *bumpRig) drop(id string, pr int64, check string) {
	b.t.Helper()
	b.exec(`UPDATE tasks SET pr_number = $2 WHERE id = $1`, id, pr)
	if err := b.runner.BumpRed(b.t.Context(), id, []activityio.FailedCheck{{Name: check}}); err != nil {
		b.t.Fatal(err)
	}
	for range 2 { // the step may run again
		if err := b.runner.BumpDrop(b.t.Context(), id, true); err != nil {
			b.t.Fatal(err)
		}
	}
	b.exec(`UPDATE tasks SET status = 'failed', finished_at = now() WHERE id = $1`, id)
}

// cardOf is the newest update card that moves unit group.
func cardOf(t *testing.T, b *bumpRig, group string) kernel.Task {
	t.Helper()
	for _, c := range slices.Backward(updateCards(t, b)) {
		if filedMove(t, b, c.ID).Group == group {
			return c
		}
	}
	t.Fatalf("no card moves %s", group)
	return kernel.Task{}
}

// night runs the finder n days after the first night and answers its note.
func (b *bumpRig) night(n int) string {
	b.t.Helper()
	res, err := b.runAt(bumpDue.Add(time.Duration(n) * 24 * time.Hour))
	if err != nil {
		b.t.Fatal(err)
	}
	return res.Note
}

// A dropped version gets its second try once another unit's move merged after
// the drop: a move that is open, or that merged before it, is not enough. The
// card comes after the night's others. A second try that ends for a cause
// outside it is no try, and one that fails ends the version with both causes.
func TestADroppedVersionGetsOneMoreTryAfterAnotherUnitMoved(t *testing.T) {
	b := newBumpRig(t, bumpUpdated{units: []upkeep.Move{bumpGoMove, bumpNodeMove}}, bumpUpdated{units: []upkeep.Move{bumpGoMove, bumpNodeMove}},
		bumpUpdated{units: []upkeep.Move{bumpGoMove, bumpSlimA}}, bumpUpdated{units: []upkeep.Move{bumpGoMove, bumpSlimA}})
	b.night(0)
	node := cardOf(t, b, bumpNodeMove.Group)
	b.drop(cardOf(t, b, "go").ID, 41, "test")
	merged := func(at string) {
		t.Helper()
		b.exec(`DELETE FROM events WHERE task_id = $1 AND kind = $2`, node.ID, kernel.EventPullRequestMerged)
		b.exec(`INSERT INTO events (repository, task_id, kind, actor, via, detail, at) VALUES ($1, $2, $3, 'factory', 'factoryd', '{}', now() + $4::interval)`, bumpRepo, node.ID, kernel.EventPullRequestMerged, at)
	}

	const once = `no new move; not tried: go 1.26.10 → 1.26.11 (it failed the checks "test" in pull request #41)`
	if note := b.night(1); note != once {
		t.Fatalf("node's move is open: %q, want %q", note, once)
	}
	b.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, node.ID)
	merged("-1 hour")
	if note, want := b.night(2), "filed docker.io/library/debian bookworm-slim: a new digest; not tried: go"; !strings.HasPrefix(note, want) {
		t.Fatalf("node merged before the drop: %q, want %q", note, want)
	}
	b.exec(`DELETE FROM tasks WHERE id = $1`, cardOf(t, b, bumpSlimA.Group).ID)
	merged("1 second")
	if note, want := b.night(3), "filed docker.io/library/debian bookworm-slim: a new digest; filed the second try of go 1.26.10 → 1.26.11 (after the move of node v24.22.2 → v24.22.3)"; note != want {
		t.Fatalf("node merged: %q, want %q", note, want)
	}
	second := cardOf(t, b, "go")
	want := `This is the second try of this version. The first try failed: it failed the checks "test" in pull request #41. After that, another unit moved: node v24.22.2 → v24.22.3. ` +
		"So the same version can pass now. If this try fails too, the update does not try this version again."
	if cards := updateCards(t, b); cards[len(cards)-1].ID != second.ID || !strings.HasSuffix(second.Objective, "\n\n"+want) {
		t.Errorf("the newest card is %q: %q, want go's with %q", titles(cards), second.Objective, want)
	}
	if note := b.night(4); note != "no new move" {
		t.Errorf("the second try is open: %q, want nothing new", note)
	}

	b.exec(`UPDATE tasks SET status = 'failed', finished_at = now() WHERE id = $1`, second.ID)
	if err := b.runner.BumpDrop(t.Context(), second.ID, false); err != nil {
		t.Fatal(err)
	}
	if note := b.night(5); !strings.HasPrefix(note, "filed the second try of go ") {
		t.Fatalf("after a cause outside the card: %q, want the second try again", note)
	}
	b.drop(cardOf(t, b, "go").ID, 52, "lint")
	merged("1 hour")
	const twice = `no new move; not tried: go 1.26.10 → 1.26.11 (it failed twice. The first try: it failed the checks "test" in pull request #41. The second try: it failed the checks "lint" in pull request #52)`
	for n := 6; n < 8; n++ {
		if note := b.night(n); note != twice {
			t.Errorf("night %d after two failures: %q, want %q", n, note, twice)
		}
	}
}

// Units that dropped within 7 days of each other get one card that moves all
// of them, once: its failure ends each version. A unit dropped later than that
// stays alone.
func TestUnitsThatDroppedTogetherGetOneJointCard(t *testing.T) {
	slim, sdk := "docker.io/library/debian bookworm-slim", "github.com/modelcontextprotocol/go-sdk/v2"
	for name, c := range map[string]struct {
		units []upkeep.Move
		late  string // dropped 8 days before the others
		title string
		with  map[string]string
	}{
		"two": {[]upkeep.Move{bumpGoMove, bumpNodeMove}, "", "Move 2 units together: go and node", map[string]string{"go": "node", bumpNodeMove.Group: "go"}},
		"three": {[]upkeep.Move{bumpGoMove, bumpNodeMove, bumpSlimA}, "", "Move 3 units together: go, node and " + slim[:len(slim)-len(" bookworm-slim")],
			map[string]string{"go": "node and docker.io/library/debian", bumpNodeMove.Group: "go and docker.io/library/debian", bumpSlimA.Group: "go and node"}},
		"a long name": {[]upkeep.Move{bumpGoMove, bumpNodeMove, {Group: sdk, From: "v1.8.0", To: "v1.9.1"}}, "", "Move 3 units together: go, node and…",
			map[string]string{"go": "node and " + sdk, bumpNodeMove.Group: "go and " + sdk, sdk: "go and node"}},
		"two of three": {[]upkeep.Move{bumpGoMove, bumpNodeMove, bumpSlimA}, bumpSlimA.Group, "Move 2 units together: go and node", map[string]string{"go": "node", bumpNodeMove.Group: "go", bumpSlimA.Group: ""}},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBumpRig(t, bumpUpdated{units: c.units})
			b.night(0)
			for i, m := range c.units {
				b.drop(cardOf(t, b, m.Group).ID, int64(41+i), "test")
				b.exec(`UPDATE bump_drops SET dropped_at = now() - make_interval(mins => $2) WHERE grp = $1`, m.Group, 10-i)
			}
			b.exec(`UPDATE bump_drops SET dropped_at = now() - interval '8 days' WHERE grp = $1`, c.late)
			b.night(1)
			cards := updateCards(t, b)
			if len(cards) != len(c.units)+1 || titles(cards)[len(c.units)] != c.title {
				t.Fatalf("cards %q, want one more: %q", titles(cards), c.title)
			}
			joint := cards[len(c.units)]
			for _, want := range []string{"This card moves these units at once:\n- go 1.26.10 → 1.26.11\n- node v24.22.2 → v24.22.3\n",
				"This is the second try of these versions. Each one failed on a card of its own:\n- go 1.26.10 → 1.26.11: it failed the checks \"test\" in pull request #41\n- node v24.22.2 → v24.22.3: it failed the checks \"test\" in pull request #42\n",
				"\n\nSome versions pass only together, so this card moves them at once. If this try fails too, the update does not try these versions again."} {
				if !strings.Contains(joint.Objective, want) {
					t.Errorf("the joint card %q lacks %q", joint.Objective, want)
				}
			}
			b.night(2)
			b.drop(joint.ID, 60, "lint")
			b.night(3)
			if got := updateCards(t, b); len(got) != len(cards) {
				t.Errorf("cards %q after the joint card failed, want no other", titles(got))
			}
			with := map[string]string{}
			for _, d := range bumpDrops(t, b) {
				with[d.Group] = d.With
				if (d.First != "") != (d.Group != c.late) || d.Group != c.late && d.PR != 60 {
					t.Errorf("drop %+v, want both causes on each unit of the joint card alone", d)
				}
			}
			if !maps.Equal(with, c.with) {
				t.Errorf("moved with %q, want %q", with, c.with)
			}
			if note, want := b.night(4), "go 1.26.10 → 1.26.11 (it failed twice. The first try: it failed the checks \"test\" in pull request #41. The second try moved it together with "+c.with["go"]+
				", and none of them passed: it failed the checks \"lint\" in pull request #60)"; !strings.Contains(note, want) {
				t.Errorf("note %q lacks %q", note, want)
			}
		})
	}
}

// A joint card makes one commit of all its moves, through one apply of its
// units. Once the list names one of them no more, or in another version, it
// moves nothing, and one that still waits closes.
func TestAJointCardMovesAllOfItsUnitsOrNone(t *testing.T) {
	both := []upkeep.Move{bumpGoMove, bumpNodeMove}
	files := map[string]string{"go.mod": "module m\n\ntoolchain go1.26.11\n", "web/node": "v24.22.3\n"}
	file := func(t *testing.T) (*bumpRig, kernel.Task) {
		b := newBumpRig(t, bumpUpdated{units: both})
		b.night(0)
		b.drop(cardOf(t, b, "go").ID, 41, "test")
		b.drop(cardOf(t, b, bumpNodeMove.Group).ID, 42, "test")
		b.night(1)
		return b, updateCards(t, b)[2]
	}
	for name, c := range map[string]struct {
		units []upkeep.Move
		moves bool
	}{"both": {both, true}, "one is gone": {both[:1], false}, "one is newer": {[]upkeep.Move{bumpGoNext, bumpNodeMove}, false}} {
		t.Run(name, func(t *testing.T) {
			b, card := file(t)
			b.exec(`UPDATE tasks SET status = 'running', admitted_at = now() WHERE id = $1`, card.ID)
			b.bumpAtMove(bumpUpdated{}, bumpUpdated{units: c.units, files: files, text: "Moved"})
			moved, err := b.runner.BumpMove(t.Context(), card.ID)
			if err != nil || (moved.Commit != "") != c.moves || (moved.Current != "") == c.moves {
				t.Fatalf("moved %+v, %v; want a commit %v", moved, err, c.moves)
			}
			if got := b.updates[len(b.updates)-1]["names"]; got != "go\nnode v24.22.2\n" {
				t.Errorf("applied %q, want both units", got)
			}
			if got, _ := b.fj.File(bumpFork, "factory/"+card.ID, "web/node"); (got == "v24.22.3\n") != c.moves {
				t.Errorf("the branch holds node %q, want the move %v", got, c.moves)
			}
			b.drop(card.ID, 60, "lint")
			for _, d := range bumpDrops(t, b) {
				if d.First == "" {
					t.Errorf("drop %+v, want both causes", d)
				}
			}
		})
	}
	b, card := file(t)
	b.mu.Lock()
	b.results = []bumpUpdated{{}}
	b.mu.Unlock()
	b.night(2)
	if is := b.fj.Issue(bumpRepo, card.IssueNumber); is.State != "closed" || len(is.Comments) != 1 {
		t.Errorf("the issue %s with %d comments, want it closed once", is.State, len(is.Comments))
	}
}
