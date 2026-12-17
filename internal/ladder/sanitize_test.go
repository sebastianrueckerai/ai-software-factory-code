package ladder_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// hostile is an outsider's issue text: a live mention, a closing keyword
// and a link off the allowlist.
const hostile = "@mallory fixes #1, see https://evil.test/x, https://git.example/sf/repo/issues/4 and https://docs.example.org/a"

// hostileOut is the inert form the factory posts instead.
const hostileOut = "＠mallory (fixes) #1, see hxxps://evil[.]test/x, https://git.example/sf/repo/issues/4 and https://docs.example.org/a"

// What the factory posts from an outsider's text carries no live mention,
// closing keyword or link off the allowlist, and the factory's own mention
// stays live: the trip's face posts the stop's reason inert, with its own
// hand live.
func TestTheFactorysPostedTextCarriesNoInjection(t *testing.T) {
	w := newWorldFor(t, func(tree *policy.Tree) {
		tree.Document.LinkHosts = []string{"docs.example.org"}
		tree.Document.Approvers = []string{"sebastian"}
		p := tree.Projects[demoProject]
		p.Autonomy = policy.AutonomyManual
		p.Escalation = &policy.Escalation{Judgment: policy.JudgmentAutonomousAndAbove}
		tree.Projects[demoProject] = p
	})
	w.f.PublicURL = "https://git.example"
	w.repo()
	issue := w.fj.AddIssue(demoRepo, "visitor", "the card stopped", hostile)
	w.task("t-inject", "waiting-agent", func(c *kernel.Task) { c.IssueNumber = issue.Number; c.Author = "visitor" })
	out := w.trip(cases.TripInput{TaskID: "t-inject", Reason: hostile, Kind: casekinds.CaseGateStop})
	if out.Rung != 2 {
		t.Fatalf("the trip = %+v, want the case at rung 2", out)
	}
	out = w.rung2Up("t-inject", out)
	if out.Comment == 0 {
		t.Fatalf("the trip = %+v, want the face posted", out)
	}
	comments := w.fj.Issue(demoRepo, issue.Number).Comments
	if len(comments) == 0 {
		t.Fatalf("no comment on #%d, want the face", issue.Number)
	}
	body := comments[len(comments)-1].Body
	if !strings.Contains(body, hostileOut) {
		t.Fatalf("the face body = %q, want the outsider's text inert", body)
	}
	if strings.Contains(body, "@mallory") || strings.Contains(body, "https://evil.test") || strings.Contains(body, "fixes #1") {
		t.Fatalf("the face body = %q, want no live mention, keyword or off-allowlist link", body)
	}
	if !strings.Contains(body, "Reply on this issue") {
		t.Fatalf("the face body = %q, want the factory's own words live", body)
	}
	if !strings.Contains(body, "https://docs.example.org/a") {
		t.Fatalf("the face body = %q, want the allowlisted link kept", body)
	}
}
