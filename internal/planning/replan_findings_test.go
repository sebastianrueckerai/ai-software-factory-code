package planning_test

import (
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
)

// replanTestCriterion is a sound test criterion.
func replanTestCriterion(id, suite string) answers.Criterion {
	return answers.Criterion{ID: id, Kind: "test", Promise: "The queue resolves a link.", Claim: "a queued link resolves",
		Inputs: "GET /abc", Expected: "302", Suite: suite, Name: "TestRedirect"}
}

func TestReplanFilingJudgesARevisionByThePlanRecord(t *testing.T) {
	cases := map[string]struct {
		rev1 func() answers.ReplanAnswer
		edit func(f *replanFiling, plan *answers.ReplanAnswer)
		want []string
	}{
		"a clean revision": {},
		"R1 a from of no old card": {edit: func(f *replanFiling, p *answers.ReplanAnswer) { p.Cards = append(p.Cards, replanFrom("web", "nope")) },
			want: []string{"card web: from nope names no card of this plan's record. Name an old card's key, or #<issue> of a card the findings list without a key"}},
		"R2 a from of a merged card": {edit: func(f *replanFiling, p *answers.ReplanAnswer) { p.Cards = append(p.Cards, replanFrom("api2", "api")) },
			want: []string{"card api2: from api, which merged: its work is on main, so start from main and leave from out"}},
		"R3 two cards from one": {edit: func(f *replanFiling, p *answers.ReplanAnswer) { p.Cards = append(p.Cards, replanFrom("cli3", "cli")) },
			want: []string{"cards cli2 and cli3: both start from cli. One card carries an old card's work: keep the from on cli2 and start cli3 from main"}},
		"R4 a closed card kept": {edit: func(f *replanFiling, p *answers.ReplanAnswer) { p.Cards = append(p.Cards, f.record.Cards[3]) },
			want: []string{`card cli ended closed: leave its key out, and add a card with "from": "cli" to go on from its work`}},
		"R4 a card closed before it started kept": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.setStatus("t-docs", "closed")
			p.Cards = append(p.Cards, f.record.Cards[2])
		}, want: []string{"card docs ended closed before it started: leave its key out, and add its work under a new key"}},
		"a merged card on main left out stays on main": {edit: func(f *replanFiling, p *answers.ReplanAnswer) { p.Cards = p.Cards[1:] }},
		"a merged card on main taken off main": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.cutOffMain()
			f.revert("api")
			p.Cards = p.Cards[1:]
		}},
		"R2 a from of a card the revision takes off main": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.cutOffMain()
			f.revert("api")
			p.Cards = append(p.Cards[1:], replanFrom("api2", "api"))
		}, want: []string{"card api2: from api, which this revision takes off main: its work leaves main only after this filing, so no card can land it yet. " +
			"Leave api out of the cards to take off main and start api2 from main to change it there, or leave from out"}},
		"take_off_main names a card the revision keeps": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.cutOffMain()
			f.revert("api")
		}, want: []string{"the revision keeps api and takes it off main. Leave its key out of the revision's cards to take its work off main, or leave it out of the cards to take off main"}},
		"take_off_main names a card whose criterion the criteria still cite": {rev1: replanQueueRev1, edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.cutOffMain()
			f.revert("api")
			p.Cards = p.Cards[1:]
			p.Cards[1].Acceptance = append(p.Cards[1].Acceptance,
				answers.Item{Criterion: "queue_resolves", Text: "GET /abc answers 302"}, answers.Item{Criterion: "other", Text: "the other"})
			p.Cards[2].Acceptance = append(p.Cards[2].Acceptance,
				answers.Item{Criterion: "queue_resolves", Text: "GET /abc answers 302"}, answers.Item{Criterion: "other", Text: "the other"})
			p.Criteria = append(p.Criteria, replanTestCriterion("queue_resolves", "cli2/"),
				answers.Criterion{ID: "other", Kind: "test", Promise: "the other holds", Claim: "c", Inputs: "i", Expected: "e", Suite: "cli2/", Name: "TestOther"})
		}, want: []string{"the revision takes api off main, and api met queue_resolves that this revision's criteria still cite: its work leaves main, so the criteria lose their proof. Keep api's key and leave it out of the cards to take off main, or file queue_resolves again, each under a new id with replaces"}},
		"take_off_main names a card whose criterion the revision re-filed under a new id": {rev1: replanQueueRev1, edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.cutOffMain()
			f.appendRecordCriterion(replanTestCriterion("queue_resolves", "cli2/"))
			f.revert("api")
			refiled := replanTestCriterion("queue_resolves_2", "cli2/")
			refiled.Replaces = "queue_resolves"
			p.Cards = p.Cards[1:]
			p.Cards[1].Acceptance = append(p.Cards[1].Acceptance, answers.Item{Criterion: "queue_resolves_2", Text: "GET /abc answers 302"})
			p.Cards[2].Acceptance = append(p.Cards[2].Acceptance, answers.Item{Criterion: "queue_resolves_2", Text: "GET /abc answers 302"})
			p.Criteria = append(p.Criteria, refiled)
		}},
		"take_off_main names a card that met only an invariant": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.cutOffMain()
			f.revert("api")
			p.Cards = p.Cards[1:]
		}},
		"a card taken off main kept": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.reverted("t-api")
		}, want: []string{`card api was taken off main: leave its key out, and add a card with "from": "api" to land it again from salvage`}},
		"a card taken off main landed again from salvage": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.reverted("t-api")
			p.Cards[0] = replanFrom("api2", "api")
		}},
		"the integration card taken off main kept": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.reverted("t-int")
			p.Cards[3] = f.record.Cards[4]
		}, want: []string{`card int was taken off main: leave its key out, and add a card with "from": "int" to land it again from salvage`}},
		"R6 the merged integration card kept": {edit: func(f *replanFiling, p *answers.ReplanAnswer) { p.Cards[3] = f.record.Cards[4] },
			want: []string{"card int is the integration card and merged: leave its key out. The revision's new integration card checks the whole feature again"}},
		"R7 a started card changed": {edit: func(f *replanFiling, p *answers.ReplanAnswer) { p.Cards[1].Brief = "the ui, wider" },
			want: []string{"card ui started against revision 1: keep its entry as revision 1 has it, or leave its key out to stop it"}},
		"R7 a started card's follow-up moved to the card that goes on from the one it named": {rev1: func() answers.ReplanAnswer {
			r := replanRecord("the docs")
			r.Cards[1].FollowUps = []answers.FollowUp{{What: "the cli flag", Card: "cli"}}
			return r
		}, edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			p.Cards[1].FollowUps = []answers.FollowUp{{What: "the cli flag", Card: "cli2"}}
		}},
		"R8 the cut card's work unnamed": {edit: func(f *replanFiling, p *answers.ReplanAnswer) { f.cut("t-ui", true) },
			want: []string{`the cut card #3 holds work on its branch: name "ui" in the "from" of the card that lands it`}},
		"R8 the cut card's work named": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.cut("t-ui", true)
			p.Cards[1] = replanFrom("ui2", "ui")
		}},
		"a cut card with no work": {edit: func(f *replanFiling, p *answers.ReplanAnswer) { f.cut("t-ui", false) }},
		"R9 a kept key names from": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			p.Cards[2] = f.record.Cards[2]
			p.Cards[2].From = "cli"
		}, want: []string{"card docs: keeps an old key and names from. Give docs a new key, since a card that starts from another card's work takes a new key"}},
		"R9 a delta card's key names from": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.card("t-fix", "fix", 9, "running", 2)
			p.Cards = append(p.Cards, replanFrom("fix", "docs"))
		}, want: []string{"card fix: keeps an old key and names from. Give fix a new key, since a card that starts from another card's work takes a new key"}},
		"a key of the revision before with no card row is no old key": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.appendRecordCard(replanFrom("web", "cli"))
			p.Cards = append(p.Cards, replanFrom("web", "docs"))
		}},
		"R10 a kept card's work carried by a new card": {edit: func(f *replanFiling, p *answers.ReplanAnswer) { p.Cards = append(p.Cards, replanFrom("ui2", "ui")) },
			want: []string{"card ui2: starts from ui, which this revision keeps. Drop ui's key or start ui2 from main"}},
		"the plan card's own work named by its issue": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.cut("p", true)
			p.Cards = append(p.Cards, replanFrom("web", "#1"))
		}},
		"R8 the plan card's own work unnamed": {edit: func(f *replanFiling, p *answers.ReplanAnswer) { f.cut("p", true) },
			want: []string{`the cut card #1 holds work on its branch: name "#1" in the "from" of the card that lands it`}},
		"R8 a cut successor's continued work unnamed": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.cutSuccessor(true)
			p.Cards = slices.Delete(p.Cards, 1, 2)
		}, want: []string{`the cut card #10 holds work on its branch: name "ui" in the "from" of the card that lands it`}},
		"a cut successor's continued work named by its key": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.cutSuccessor(true)
			p.Cards[1] = replanFrom("ui2", "ui")
		}},
		"R4 a cut successor's key kept, judged once by its card": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.cutSuccessor(true)
		}, want: []string{`card ui ended closed: leave its key out, and add a card with "from": "ui" to go on from its work`,
			`the cut card #10 holds work on its branch: name "ui" in the "from" of the card that lands it`}},
		"a second clean revision keeps cli2's from": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.refiled()
		}},
		"R9 a kept key's from changed": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.refiled()
			p.Cards[2].From = "docs"
		}, want: []string{"card cli2: keeps an old key and names from. Give cli2 a new key, since a card that starts from another card's work takes a new key"}},
		"a kept from whose card left the record": {edit: func(f *replanFiling, p *answers.ReplanAnswer) {
			f.appendRecordCard(replanFrom("web", "#1"))
			p.Cards = append(p.Cards, replanFrom("web", "#1"))
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := replanFilingWorld(t)
			if tc.rev1 != nil {
				f = replanFilingWorldRev1(t, tc.rev1())
			}
			plan := f.clean()
			if tc.edit != nil {
				tc.edit(f, &plan)
			}
			got := f.file(plan)
			if !slices.Equal(got.Findings, tc.want) {
				t.Errorf("findings %q, want %q", got.Findings, tc.want)
			}
		})
	}
}

func TestReplanFilingRefusesARevertNamingACardItCannotTakeOffMain(t *testing.T) {
	for name, tc := range map[string]struct {
		reverted string
		keys     []string
		want     []string
	}{
		"no card":         {keys: []string{"nope"}, want: []string{"plan: the revision takes nope off main, and nope is no card of this plan's record. Name the key of a merged card"}},
		"not merged":      {keys: []string{"ui"}, want: []string{"plan: the revision takes ui off main, and ui has not merged: its work is not on main. Leave it out of the cards to take off main"}},
		"already off":     {reverted: "t-api", keys: []string{"api"}, want: []string{"plan: the revision takes api off main, and api was taken off main already. Leave it out of the cards to take off main"}},
		"the integration": {keys: []string{"int"}, want: []string{"plan: the revision takes int off main, and int is the integration card, whose code stays on main. Leave it out of the cards to take off main"}},
	} {
		t.Run(name, func(t *testing.T) {
			f := replanFilingWorld(t)
			f.cutOffMain()
			if tc.reverted != "" {
				f.reverted(tc.reverted)
			}
			if got := f.tryRevert(tc.keys); !slices.Equal(got, tc.want) {
				t.Fatalf("findings %q, want %q", got, tc.want)
			}
		})
	}
}

// replanQueueRev1 is a first revision whose api card met a queue_resolves test criterion.
func replanQueueRev1() answers.ReplanAnswer {
	r := replanRecord("the docs")
	r.Criteria = append(r.Criteria, replanTestCriterion("queue_resolves", "cli2/"))
	r.Cards[0].Acceptance = append(r.Cards[0].Acceptance, answers.Item{Criterion: "queue_resolves", Text: "GET /abc answers 302"})
	return r
}
