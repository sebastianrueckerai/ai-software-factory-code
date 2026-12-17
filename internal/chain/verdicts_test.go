package chain_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// A skipped run never ran the change, and a cancelled one is superseded by
// the next push's run: each holds the head pending, with no repair.
func TestASkippedOrCancelledRunHoldsTheHeadPending(t *testing.T) {
	for _, status := range []string{"skipped", "cancelled", "running", "waiting"} {
		t.Run(status, func(t *testing.T) {
			r := newVerdictRig(t, map[string]policy.ProjectConfig{"demo": project(verdictDemo)})
			sha := r.push(verdictDemo)
			r.run(verdictDemo, sha, status)
			r.tick()
			if _, got := r.head(verdictDemo); got != "pending" {
				t.Fatalf("head %s, want pending", got)
			}
			if cards := r.cards(verdictDemo, kernel.SourceChainRepair); len(cards) != 0 {
				t.Fatalf("repair cards %+v, want none", cards)
			}
			_, findings, _ := r.poller.CommitVerdict(t.Context(), verdictDemo, sha)
			if want := fmt.Sprintf("CI run 1 %s (%s/%s/actions/runs/1)", status, public, verdictDemo); !slices.Equal(findings, []string{want}) {
				t.Fatalf("findings %q, want %q", findings, want)
			}
		})
	}
}

// A required context missing on the commit holds the head pending, and so
// does one still pending; success and skipped pass, failure and error fail
// the head, each named by its line.
func TestARequiredContextDecidesBesideTheRuns(t *testing.T) {
	for _, c := range []struct{ state, verdict, finding string }{
		{"", "pending", "required context factory/roll: not reported"},
		{"pending", "pending", "required context factory/roll: pending"},
		{"success", "success", ""},
		{"failure", "failure", "required context factory/roll: failure"},
		{"error", "failure", "required context factory/roll: error"},
	} {
		t.Run(c.verdict+"-"+c.state, func(t *testing.T) {
			r := newVerdictRig(t, map[string]policy.ProjectConfig{"demo": project(verdictDemo, "factory/roll")})
			r.poller.Own = kernel.Repo{Owner: "sf", Name: "demo"} // no repair card: the verdict alone
			sha := r.push(verdictDemo)
			r.run(verdictDemo, sha, "success")
			if c.state != "" {
				r.status(verdictDemo, sha, "factory/roll", c.state, "")
			}
			r.tick()
			if _, got := r.head(verdictDemo); got != c.verdict {
				t.Fatalf("head %s, want %s", got, c.verdict)
			}
			_, findings, err := r.poller.CommitVerdict(t.Context(), verdictDemo, sha)
			if err != nil || strings.Join(findings, "") != c.finding {
				t.Fatalf("findings %q, %v; want %q", findings, err, c.finding)
			}
		})
	}
}

// The three image jobs are the run: with the roll still pending the head
// stays pending and ends no card it carries, and a day's bound calls
// no stall before it passes.
func TestAGreenRunWithAPendingRequiredStatusStaysPendingWithinItsBound(t *testing.T) {
	c := project(verdictDemo, "factory/roll")
	c.Chain.Stall = 24 * time.Hour
	r := newVerdictRig(t, map[string]policy.ProjectConfig{"demo": c})
	var ended []string
	r.poller.End = func(_ context.Context, id string, _ int64) error { ended = append(ended, id); return nil }
	sha := r.push(verdictDemo)
	r.merged(12, sha)
	r.run(verdictDemo, sha, "success")
	r.status(verdictDemo, sha, "factory/roll", "pending", "")
	r.tick()
	r.past()
	r.tick()
	if _, got := r.head(verdictDemo); got != "pending" || len(ended) != 0 {
		t.Fatalf("head %s, ended %q; want pending within the bound, and the merged card not ended", got, ended)
	}
	if open, _ := r.alerts(alerts.AlertChainStalled, verdictDemo); len(open) != 0 || len(r.cards(verdictDemo, kernel.SourceChainStall)) != 0 {
		t.Fatalf("stall alerts %+v, want no stall within the bound", open)
	}
}
