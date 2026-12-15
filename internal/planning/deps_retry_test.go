package planning_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func branchHead(t *testing.T, w *world, branch string) (string, bool) {
	t.Helper()
	sha, err := w.fj.BranchHeadSHA(context.Background(), botUser, "linkshort", branch)
	return sha, err == nil
}

// Retrying failed card A files its replacement with A's plan, key, process,
// priority, author and base on a new issue. It takes A's key, dependencies
// and dependents, copies its branch, starts it, wakes the dependents and
// closes A's issue as the bot.
func TestRetryKeepsTheCardsPlanPath(t *testing.T) {
	const failed = "It failed: wall-clock cap reached"
	for name, branch := range map[string]bool{"branch": true, "no branch": false} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			w := retryWorld(t)
			if !branch {
				if err := w.fj.DeleteBranch(ctx, botUser, "linkshort", "factory/t-a"); err != nil {
					t.Fatal(err)
				}
			}
			w.f.Issue(repo, 4).State = "closed"
			w.f.Issue(repo, 5).DependsOn = []forgetest.IssueRef{{Repo: repo, Number: 4}}
			w.f.Issue(repo, 6).DependsOn = []forgetest.IssueRef{{Repo: repo, Number: 5}}
			issue, err := w.runner.RetryCard(ctx, "t-a", "alice")
			if err != nil || issue != 9 {
				t.Fatalf("RetryCard = %d, %v; want #9", issue, err)
			}
			cards := w.cardsByKey()
			n := cards["links-api"]
			if len(cards) != 3 || n.ID != retryReplacement || n.ID != factoryd.RetryID("t-a") || cards["redirects"].ID != "t-b" {
				t.Fatalf("plan cards %v, want the foundation, the replacement of A and B", slices.Sorted(depsKeys(cards)))
			}
			if n.Status != "queued" || n.Track != policy.TrackDirect || !slices.Equal(n.RequiredCapabilities, []string{policy.ClassCoder}) ||
				n.Process != "spec" || n.Source != kernel.SourcePlan || n.Parent != "t-plan" ||
				n.Kind != "agent" || n.Priority != 2 || n.RiskClass != "standard" || n.BudgetEUR != 2 || n.Author != "sebastian" || !n.AuthorWriter ||
				n.SHA != "b0" || n.IssueNumber != 9 || n.Repository != repo || n.Objective != retryTitle+"\n\nContinues #5.\n\n"+retryBody+"\n\n"+failed {
				t.Fatalf("replacement = %+v", n)
			}
			if a := w.task("t-a"); a.PlanKey != "" || a.Status != "failed" {
				t.Fatalf("A = %s with key %q, want failed without a key", a.Status, a.PlanKey)
			}
			is := w.f.Issue(repo, 9)
			if is.Title != retryTitle || !strings.HasSuffix(is.Body, failed+"\n\n<!-- factoryd retry of t-a -->") || !strings.HasPrefix(is.Body, "Continues #5.") ||
				is.User != botUser || !slices.Equal(is.Labels, []string{"agent", "state/queued"}) {
				t.Fatalf("issue #9 = %+v", is)
			}
			if d, err := w.pg.Dependencies(ctx, n.ID); err != nil || len(d) != 1 || d[0].TaskID != "t-f" {
				t.Fatalf("the replacement depends on %+v, %v; want t-f", d, err)
			}
			if d, err := w.pg.Dependencies(ctx, "t-b"); err != nil || len(d) != 1 || d[0].TaskID != n.ID {
				t.Fatalf("B depends on %+v, %v; want the replacement", d, err)
			}
			if got := w.f.Issue(repo, 9).DependsOn; !slices.Equal(got, []forgetest.IssueRef{{Repo: repo, Number: 4}}) {
				t.Fatalf("issue #9 depends on %v, want #4", got)
			}
			if got := w.f.Issue(repo, 6).DependsOn; !slices.Equal(got, []forgetest.IssueRef{{Repo: repo, Number: 9}}) {
				t.Fatalf("issue #6 depends on %v, want #9 in place of #5", got)
			}
			if head, ok := branchHead(t, w, "factory/"+n.ID); ok != branch {
				t.Fatalf("branch factory/%s = %q (%v), want one only when A's branch exists", n.ID, head, ok)
			} else if a, _ := branchHead(t, w, "factory/t-a"); branch && head != a {
				t.Fatalf("branch factory/%s at %q, want A's head %q", n.ID, head, a)
			}
			if got := w.issueCommentsOn(5); !slices.Equal(got, []string{"Retried as #9."}) || w.f.Issue(repo, 5).State != "closed" {
				t.Fatalf("#5: comments %q, state %q; want the retry's comment and closed", got, w.f.Issue(repo, 5).State)
			}
			events, err := w.pg.IntakeEvents(ctx, "t-a")
			if err != nil || !slices.ContainsFunc(events, func(e factoryd.IntakeEvent) bool { return e.Kind == factoryd.IntakeFactoryClosed }) {
				t.Fatalf("intake events %+v, %v; want factoryd's record of closing #5", events, err)
			}
			if !slices.Equal(w.wf.startedIDs(), []string{n.ID}) || !slices.Equal(w.wf.signalLines(), []string{"t-b dep_ended "}) {
				t.Fatalf("started %q, signals %q; want the replacement started and dep_ended to B", w.wf.startedIDs(), w.wf.signalLines())
			}
			var created map[string]any
			for _, e := range w.depsTimeline(n.ID) {
				if e["step"] == factoryd.StepEvent && e["event"] == kernel.EventCardCreated {
					created = e
				}
			}
			if created == nil || created["by"] != "alice" || created["plan"] != "t-plan" || created["replaces"] != "t-a" {
				t.Fatalf("the replacement's card_created = %v", created)
			}
			var retried map[string]any
			for _, e := range w.depsTimeline("t-a") {
				if e["step"] == "retried" {
					retried = e
				}
			}
			if retried == nil || retried["as"] != n.ID || retried["issue"] != float64(9) || retried["by"] != "alice" {
				t.Fatalf("A's retried step = %v", retried)
			}
		})
	}
}

func depsKeys[K comparable, V any](m map[K]V) func(func(K) bool) {
	return func(yield func(K) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// A failed card outside a plan is retried as a plan card is: its
// replacement keeps its source and takes its dependencies and dependents, on
// the direct track the failed card ran on. The failed card's issue closes,
// and a second retry is refused and acts on nothing.
func TestRetryReplacesAFailedCardOutsideAPlanOnce(t *testing.T) {
	const objective = "Fix the redirect loop\n\nThe redirect loops."
	ctx := context.Background()
	w := retryWorld(t, func(c *kernel.Task) {
		if c.ID == "t-a" || c.ID == "t-b" {
			c.Source, c.Parent, c.PlanKey = "webhook", "", ""
		}
		if c.ID == "t-a" {
			c.Objective, c.TrackOpen = objective, true
		}
	})
	issue, err := w.runner.RetryCard(ctx, "t-a", "alice")
	if err != nil || issue != 9 {
		t.Fatalf("RetryCard = %d, %v; want #9", issue, err)
	}
	n := w.task(retryReplacement)
	if n.Source != "webhook" || n.Parent != "" || n.PlanKey != "" || n.TrackOpen || n.Status != "queued" || n.Track != policy.TrackDirect ||
		!slices.Equal(n.RequiredCapabilities, []string{policy.ClassCoder}) || n.IssueNumber != 9 ||
		n.Objective != "Fix the redirect loop\n\nContinues #5.\n\nThe redirect loops.\n\nIt failed: wall-clock cap reached" {
		t.Fatalf("replacement = %+v", n)
	}
	if d, _ := w.pg.Dependencies(ctx, n.ID); len(d) != 1 || d[0].TaskID != "t-f" {
		t.Fatalf("the replacement depends on %+v, want t-f", d)
	}
	if d, _ := w.pg.Dependencies(ctx, "t-b"); len(d) != 1 || d[0].TaskID != n.ID {
		t.Fatalf("B depends on %+v, want the replacement", d)
	}
	if w.f.Issue(repo, 5).State != "closed" || !slices.Equal(w.wf.startedIDs(), []string{n.ID}) || !slices.Equal(w.wf.signalLines(), []string{"t-b dep_ended "}) {
		t.Fatalf("#5 %s, started %q, signals %q; want #5 closed, the replacement started and dep_ended to B", w.f.Issue(repo, 5).State, w.wf.startedIDs(), w.wf.signalLines())
	}
	for _, e := range w.depsTimeline(n.ID) {
		if e["step"] == factoryd.StepEvent && e["event"] == kernel.EventCardCreated && e["plan"] != nil {
			t.Fatalf("the replacement's card_created = %v, want one with no plan", e)
		}
	}
	requests := len(w.f.Requests())
	var no factoryd.ErrNoRetry
	if _, err := w.runner.RetryCard(ctx, "t-a", "alice"); !errors.As(err, &no) || err.Error() != "Card #5 was already retried." {
		t.Fatalf("second retry: %v, want already retried", err)
	}
	if got := len(w.f.Requests()); got != requests {
		t.Fatalf("the refused retry made %d Forgejo requests", got-requests)
	}
}
