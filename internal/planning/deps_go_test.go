package planning_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// A human card waiting on a person goes to the agents as one agent card: a go
// whose filing fails files nothing and frees the claim, the next go files the
// card, and a third is refused, so a second go never files a second card.
func TestGoFilesOneAgentCardAndOnlyOnce(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.depsLabels()
	is := w.f.AddIssue(repo, "alice", "Check the DNS", "Look at the record.")
	w.create(kernel.Task{ID: "t-human", Kind: "human", Status: "waiting-human", Track: "direct", Process: "spec", Repository: repo,
		IssueNumber: is.Number, Author: "alice", Objective: "Check the DNS\n\nLook at the record.", BudgetEUR: 2})
	const create = "POST /api/v1/repos/linkshort/linkshort/issues"
	w.f.Fail(create, http.StatusInternalServerError, `{"message":"down"}`)
	if _, err := w.runner.Go(ctx, "t-human", "alice"); err == nil || errors.As(err, new(factoryd.ErrNoGo)) {
		t.Fatalf("first go: %v, want it stopped by Forgejo", err)
	}
	if w.f.Issue(repo, is.Number+1) != nil {
		t.Fatal("the failed go filed an issue")
	}
	w.f.Unhandle(create)
	n, err := w.runner.Go(ctx, "t-human", "alice")
	if err != nil || n != is.Number+1 {
		t.Fatalf("second go = %d, %v; want issue #%d", n, err, is.Number+1)
	}
	if w.f.Issue(repo, n) == nil {
		t.Fatalf("issue #%d does not exist", n)
	}
	queued, err := w.pg.ListTasksByStatus(ctx, "queued")
	if err != nil {
		t.Fatal(err)
	}
	var agent []kernel.Task
	for _, c := range queued {
		if c.Repository == repo {
			agent = append(agent, c)
		}
	}
	if len(agent) != 1 || agent[0].Kind != "agent" || agent[0].IssueNumber != n {
		t.Fatalf("queued cards %+v, want the one agent card on #%d", agent, n)
	}
	var no factoryd.ErrNoGo
	if _, err := w.runner.Go(ctx, "t-human", "alice"); !errors.As(err, &no) || w.f.Issue(repo, n+1) != nil {
		t.Fatalf("third go: %v, issue #%d filed %v; want refused, no second card", err, n+1, w.f.Issue(repo, n+1) != nil)
	}
}

// A routine card that no run row names, the daily scan's card of a project,
// goes to the agents once: the go files one agent card that carries the
// routine label and who handed it over, and a second go is refused. The
// hand-over's claim names the agent card, the link from it to the scan
// card whose work it carries.
func TestGoHandsOverAScanCardOnce(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	w.depsLabels()
	is := w.f.AddIssue(repo, botUser, "Decide what linkshort does about 2 known vulnerabilities no update moves", "The daily scan finds them.", "human", "routine")
	w.create(kernel.Task{ID: "t-scan", Kind: "human", Status: "waiting-human", Track: "direct", Process: "spec", Repository: repo, IssueNumber: is.Number,
		Author: botUser, Source: kernel.SourceRoutine, Objective: "Decide what linkshort does about 2 known vulnerabilities no update moves\n\nThe daily scan finds them.", BudgetEUR: 2})
	n, err := w.runner.Go(ctx, "t-scan", "alice")
	if err != nil || n != is.Number+1 {
		t.Fatalf("go = %d, %v; want issue #%d", n, err, is.Number+1)
	}
	got := w.f.Issue(repo, n)
	if got == nil || !slices.Contains(got.Labels, "routine") || !strings.Contains(got.Body, "handed over by alice") {
		t.Fatalf("agent issue %+v, want the routine label and \"handed over by alice\"", got)
	}
	var no factoryd.ErrNoGo
	if _, err := w.runner.Go(ctx, "t-scan", "alice"); !errors.As(err, &no) || w.f.Issue(repo, n+1) != nil {
		t.Fatalf("second go: %v, issue #%d filed %v; want refused, no second card", err, n+1, w.f.Issue(repo, n+1) != nil)
	}
	var agent string
	if err := w.pg.DB().QueryRowContext(ctx, `SELECT id FROM tasks WHERE repository = $1 AND kind = 'agent'`, repo).Scan(&agent); err != nil {
		t.Fatal(err)
	}
	events, err := w.pg.IntakeEvents(ctx, "t-scan")
	if err != nil || len(events) != 1 || events[0].Kind != factoryd.IntakeHandover || events[0].Body != agent {
		t.Fatalf("the scan card's intake %+v (%v), want one hand-over naming agent card %s", events, err, agent)
	}
}

// A go that died between its card's issue and the card's row leaves its claim.
// The next go files the card the claim names on that issue, and a third is
// refused.
func TestAGoThatDiedAfterItsIssueFilesNoSecondOne(t *testing.T) {
	w := newWorld(t)
	w.depsLabels()
	is := w.f.AddIssue(repo, "alice", "Check the DNS", "Look at the record.")
	w.create(kernel.Task{ID: "t-human", Kind: "human", Status: "waiting-human", Track: "direct", Process: "spec", Repository: repo,
		IssueNumber: is.Number, Author: "alice", Objective: "Check the DNS\n\nLook at the record.", BudgetEUR: 2})
	if _, err := w.pg.InsertIntakeEvent(t.Context(), kernel.IntakeEvent{TaskID: "t-human", Kind: factoryd.IntakeHandover, Author: "alice", Body: "t-claimed"}); err != nil {
		t.Fatal(err)
	}
	left := w.f.AddIssue(repo, botUser, "Check the DNS", "Look at the record.\n\n<!-- factoryd card t-claimed -->")
	n, err := w.runner.Go(t.Context(), "t-human", "alice")
	if err != nil || n != left.Number {
		t.Fatalf("go = %d, %v; want the dead go's issue #%d", n, err, left.Number)
	}
	if card := w.task("t-claimed"); card.Kind != "agent" || card.IssueNumber != left.Number || w.f.Issue(repo, left.Number+1) != nil {
		t.Errorf("card %+v, a further issue %v; want the claimed card on #%d alone", card, w.f.Issue(repo, left.Number+1), left.Number)
	}
	var no factoryd.ErrNoGo
	if _, err := w.runner.Go(t.Context(), "t-human", "alice"); !errors.As(err, &no) {
		t.Errorf("the go after it: %v, want it refused", err)
	}
}
