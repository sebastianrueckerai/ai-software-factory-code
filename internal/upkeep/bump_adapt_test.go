package upkeep_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// bumpAdaptCard files the adapt card of node and a case of kind on it.
func bumpAdaptCard(t *testing.T, b *bumpRig, kind factoryd.CaseKind) (kernel.Task, factoryd.Case) {
	t.Helper()
	f, err := b.runner.BumpAdapt(t.Context(), bumpTrialIn(), 4, factoryd.AdaptInput{Group: "node v24.22.2", Trial: 2390, Checks: bumpRed})
	if err != nil {
		t.Fatal(err)
	}
	card, ok, err := b.store.Task(t.Context(), f.TaskID)
	if err != nil || !ok {
		t.Fatalf("adapt card %s: %v %v", f.TaskID, ok, err)
	}
	c, _, err := b.store.OpenCase(t.Context(), factoryd.Case{TaskID: card.ID, Repository: card.Repository, Kind: kind, StateKey: string(kind), Problem: "the card stopped"})
	if err != nil {
		t.Fatal(err)
	}
	return card, c
}

// The stop of an adapt card that no rung solved ends the card: the factory
// closes its issue, which closes the pull request and deletes the branch.
// The stop's case is withdrawn.
func TestAnAdaptCardsUnsolvedStopClosesTheCard(t *testing.T) {
	for _, kind := range []factoryd.CaseKind{factoryd.CaseSessionCap, factoryd.CaseGateStop, factoryd.CaseBudgetFloor} {
		t.Run(string(kind), func(t *testing.T) {
			b := newBumpRig(t, bumpBothUnits)
			card, c := bumpAdaptCard(t, b, kind)
			out, err := b.runner.Climb(t.Context(), card, c, factoryd.CaseFacts{Kind: kind}, 2, "")
			if err != nil || out.CaseID != c.ID || out.Rung != 3 {
				t.Fatalf("outcome %+v %v, want the case closed at rung 3", out, err)
			}
			is := b.fj.Issue(bumpRepo, card.IssueNumber)
			if is.State != "closed" || len(is.Comments) != 1 || !strings.HasPrefix(is.Comments[0].Body, "The sessions on this card did not get the checks green, and the factory agent could not solve it. The factory closes this card and its pull request") {
				t.Errorf("issue %+v, want it closed with the factory's reason", is)
			}
			if got, err := b.store.CaseByID(t.Context(), c.ID); err != nil || got.Status != factoryd.CaseWithdrawn {
				t.Errorf("case %+v %v, want it withdrawn", got, err)
			}
		})
	}
}

// A stop of an adapt card that a human answers, and a stop of a card that
// is no adapt card, end no card.
func TestAStopThatNoAdaptRuleEndsLeavesTheCardOpen(t *testing.T) {
	b := newBumpRig(t, bumpBothUnits)
	card, c := bumpAdaptCard(t, b, factoryd.CaseHumanCard)
	_, _ = b.runner.Climb(t.Context(), card, c, factoryd.CaseFacts{Kind: factoryd.CaseHumanCard}, 2, "")
	if is := b.fj.Issue(bumpRepo, card.IssueNumber); is.State == "closed" {
		t.Errorf("issue %+v: want the card open", is)
	}
	b = newBumpRig(t, bumpMoved)
	res, err := b.run()
	if err != nil {
		t.Fatal(err)
	}
	bump, _, err := b.store.Task(t.Context(), res.TaskID)
	if err != nil {
		t.Fatal(err)
	}
	c, _, err = b.store.OpenCase(t.Context(), factoryd.Case{TaskID: bump.ID, Repository: bump.Repository, Kind: factoryd.CaseSessionCap, StateKey: "cap", Problem: "the card stopped"})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = b.runner.Climb(t.Context(), bump, c, factoryd.CaseFacts{Kind: factoryd.CaseSessionCap}, 2, "")
	if is := b.fj.Issue(bumpRepo, bump.IssueNumber); is.State == "closed" {
		t.Errorf("issue %+v: want a bump card's stop to leave its card open", is)
	}
}

// An update that moves a version an earlier run dropped says so in its
// card, and counts as tried again only for the same group at the same
// version.
func TestTheBumpTriesAgainTheVersionsAnEarlierRunDropped(t *testing.T) {
	second := bumpUpdated{units: []factoryd.Move{bumpGoMove, {Group: "node v24.22.2", From: "v24.22.2", To: "v24.22.4"}}, files: bumpMoved.files}
	b := newBumpRig(t, bumpMoved, second)
	first, err := b.run()
	if err != nil {
		t.Fatal(err)
	}
	rep := factoryd.BumpReport{Run: 1, Card: first.Bump.Card, End: factoryd.BumpCard{Status: "closed", Red: true, Checks: bumpRed}, Tried: []factoryd.BumpTried{
		{Move: bumpGoMove, Issue: 5, PR: 2402, End: "dropped", Card: factoryd.BumpCard{Status: "closed", Red: true, Checks: bumpRed}},
		{Move: bumpNodeMove, Issue: 6, PR: 2403, End: "dropped", Card: factoryd.BumpCard{Status: "closed", Red: true, Checks: bumpRed}},
	}}
	if err := b.runner.BumpReport(t.Context(), bumpTrialIn(), rep); err != nil {
		t.Fatal(err)
	}
	drops, err := b.store.BumpDrops(t.Context(), bumpProject, "weekly-bump")
	if err != nil || len(drops) != 2 {
		t.Fatalf("drops %+v %v, want two", drops, err)
	}
	day := drops[0].At.UTC().Format("2006-01-02")
	res, err := b.runAt(bumpDue.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if want := "moved go 1.26.10 → 1.26.11, node v24.22.2 → v24.22.4; tried again by one run of the checks, with no session: go 1.26.10 → 1.26.11"; res.Note != want {
		t.Errorf("note %q, want %q", res.Note, want)
	}
	card, ok, err := b.store.Task(t.Context(), res.TaskID)
	if err != nil || !ok {
		t.Fatal(err)
	}
	again := "\n\nTried again: an earlier bump dropped these versions. The factory tries the same version again only by its checks, with no session, and that costs one run of the checks:\n" +
		"- go 1.26.10 → 1.26.11: dropped on " + day + ", after the checks \"pr / test (pull_request)\" failed on pull request #2402"
	if !strings.HasSuffix(strings.TrimSpace(card.Objective), again) || strings.Contains(card.Objective, "#2403") {
		t.Errorf("objective %q, want it to end with go's line alone: node's drop was another version", card.Objective)
	}
}
