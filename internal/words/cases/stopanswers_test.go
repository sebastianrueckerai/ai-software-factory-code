package cases_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// A budget floor whose review findings stand offers the overrule, a
// reverify, which a merge conflict refuses by naming what the conflict
// needs: that refusal lists the stop's answers again, and the list leaves
// the refused overrule out.
func TestAConflictAtTheBudgetFloorListsTheStopsAnswers(t *testing.T) {
	f := cases.CaseFacts{Kind: casekinds.CaseBudgetFloor, Attempts: 3, SessionCap: 3, AgentTimeCapS: 3600, SessionLeastS: 600,
		LeftEUR: 1, FloorEUR: 2, ReserveEUR: 0.5, MonthLeftEUR: 100, BudgetEUR: 20, CeilingEUR: 40, Autonomy: "auto", Model: "big",
		ReviewFindings: []string{"f1"}, Findings: []string{"f1"}, Checks: "green", PROpen: true, PR: 7, Head: "abcdef1234567", MergeConflict: "conflict in a.go"}
	const session = "the card needs a session that merges main into the branch"
	for _, c := range []struct {
		rung int
		want string
	}{
		{0, session + " (the card's answers at this stop: `extend`, `successor`, `close` and `note`)"},
		{1, session + " (the card's answers at this stop that the check-in may take: `extend` and `successor`)"},
	} {
		if got := cases.ConflictFit(f.ForRung(c.rung)); got != c.want {
			t.Errorf("rung %d: ConflictFit = %q, want %q", c.rung, got, c.want)
		}
	}
}

// A report card whose money no longer funds a session's opening, a prover
// that asks on its own case or on its escalation, takes no resume and no
// continue at any rung; room with its money goes on (the next test), and a
// close still ends it.
func TestAReportCardAtItsBudgetRunsNoMore(t *testing.T) {
	const money = "0.20 EUR is left for a session and an opening needs 0.60 EUR"
	resume, _ := cases.ActionByName(cases.ActResume)
	cont, _ := cases.ActionByName(cases.ActContinue)
	closing, _ := cases.ActionByName(cases.ActClose)
	for _, kind := range []casekinds.CaseKind{casekinds.CaseOther, casekinds.CaseAgentEscalate} {
		f := cases.CaseFacts{Kind: kind, Report: true, SessionCap: 3, AgentTimeCapS: 11400, SessionLeastS: 600,
			BudgetEUR: 5, SpentEUR: 4.8, LeftEUR: 0.2, FloorEUR: 0.6, MonthLeftEUR: 100, Model: "big"}
		for rung := 1; rung <= 3; rung++ {
			if got := resume.Refusal(f, rung, cases.Resolution{Action: cases.ActResume}); !strings.HasPrefix(got, money) {
				t.Errorf("%s, rung %d: resume refusal = %q, want it to open with %q", kind, rung, got, money)
			}
			if got := cont.Refusal(f, rung, cases.Resolution{Action: cases.ActContinue, Note: "file each test once it passes"}); !strings.HasPrefix(got, money) {
				t.Errorf("%s, rung %d: continue refusal = %q, want it to open with %q", kind, rung, got, money)
			}
			if got := closing.Refusal(f, rung, cases.Resolution{Action: cases.ActClose}); rung >= 2 && got != "" {
				t.Errorf("%s, rung %d: close refusal = %q, want none", kind, rung, got)
			}
		}
	}
}

// The prover's stop of case 14620, its facts as the case stored them: its
// session filed nothing, 10 of the plan's 39 proofs are owed, and 0.45 EUR
// of its budget is left where an opening needs 0.60 EUR, while the card's
// draw holds 2 sessions and 3.88 EUR and the pool 25 sessions and 59.88
// EUR. Its resume is refused for the money, so an extend with money is on
// offer to rung 1, to rung 2 and to the human, as at any stop of a card
// that lacks the room for its next session. With the room funded, the
// stop takes its resume and no extend.
func TestAProverWithProofsOwedAndNoMoneyIsOfferedRoomAtEveryRung(t *testing.T) {
	const measured = `{"model": "factory/big", "report": true, "attempts": 0, "autonomy": "full auto", "left_eur": 0.445702, "floor_eur": 0.6,
		"pool_left": {"eur": 59.88, "sessions": 25, "agent_time": "120h0m0s"}, "spent_eur": 4.674298, "budget_eur": 5.12, "own_time_s": 11400,
		"reserve_eur": 0.4, "session_cap": 3, "spend_share": 0.6, "agent_time_s": 0, "ceiling_eur": 15, "day_cap_eur": 300,
		"card_draw_left": {"eur": 3.88, "sessions": 2, "agent_time": "4h0m0s"}, "month_cap_eur": 800, "month_left_eur": 378.91403776900376,
		"session_least_s": 300, "agent_time_cap_s": 11400}`
	var f cases.CaseFacts
	if err := json.Unmarshal([]byte(measured), &f); err != nil {
		t.Fatal(err)
	}
	f.Kind = casekinds.CaseOther
	extend, _ := cases.ActionByName(cases.ActExtend)
	resume, _ := cases.ActionByName(cases.ActResume)
	for rung := 1; rung <= 2; rung++ {
		if why := extend.OfferRefusal(f.ForRung(rung), rung); why != "" {
			t.Errorf("rung %d: extend is not on offer: %s", rung, why)
		}
	}
	room, _ := cases.AnswerOf(cases.ActExtend)
	if !cases.AnswerHolds(room, cases.Facts{CaseFacts: f}) {
		t.Errorf("the human's Give more room does not hold on the stop")
	}
	f.LeftEUR, f.SpentEUR = 2, 3.12
	if why := resume.OfferRefusal(f.ForRung(1), 1); why != "" {
		t.Errorf("a funded stop's resume is refused: %s", why)
	}
	if why := extend.OfferRefusal(f.ForRung(1), 1); why != "this card asked a question, not for room: answer it, or give room at its cap" {
		t.Errorf("a funded stop's extend refusal = %q, want the question's", why)
	}
}

// Give more room's form carries an optional note beside the room, which
// the press's resolution holds for the next session, and the room's args
// leave out.
func TestGiveMoreRoomCarriesANoteForTheNextSession(t *testing.T) {
	a, ok := cases.AnswerOf(cases.ActExtend)
	if !ok {
		t.Fatal("no Give more room")
	}
	i := slices.IndexFunc(a.Fields, func(f cases.Field) bool { return f.Name == "note" })
	if i < 0 || a.Fields[i].Kind != cases.FieldText || a.Fields[i].Required {
		t.Fatalf("Give more room's fields = %+v, want an optional note", a.Fields)
	}
	values := map[string]string{"sessions": "1", "money": "yes", "note": "Quote the labels, as the layout criterion now says."}
	res, err := a.Press(cases.Facts{}, values, "")
	if err != nil || res.Note != values["note"] {
		t.Errorf("the press = %+v, %v; want its note %q", res, err, values["note"])
	}
	args, _, err := cases.ArgsOf(a, func(name string) string { return values[name] })
	if _, held := args["note"]; err != nil || held {
		t.Errorf("the room's args = %v, %v; want no note among them", args, err)
	}
}

// A stop on the session cap whose review findings stand offers the human
// the overrule beside the room, as the budget floor does: card #3108 stood
// at its session cap with two findings open and no way to say they were
// wrong. With no finding standing, the stop offers none.
func TestASessionCapWithOpenFindingsOffersTheOverrule(t *testing.T) {
	open := cases.Facts{CaseFacts: cases.CaseFacts{Kind: casekinds.CaseSessionCap, ReviewFindings: []string{"125d39201cee", "5138a4cefdf2"}}}
	if got, want := cases.LimitAnswers(open), []string{cases.ActExtend, cases.ActReverify + "/" + cases.VariantOverrule, cases.ActSuccessor, cases.ActClose, cases.ActNote}; !slices.Equal(got, want) {
		t.Errorf("answers with open findings %q, want %q", got, want)
	}
	if got, want := cases.LimitAnswers(cases.Facts{CaseFacts: cases.CaseFacts{Kind: casekinds.CaseSessionCap}}), []string{cases.ActExtend, cases.ActSuccessor, cases.ActClose, cases.ActNote}; !slices.Equal(got, want) {
		t.Errorf("answers with no finding %q, want %q", got, want)
	}
}

// On a monitor flag the overrule ends the findings while the card's session
// runs, since the flag's ask holds no run; a plain reverify there does
// nothing, and an overrule with no finding standing has nothing to end.
func TestAMonitorFlagTakesTheOverruleWhileTheCardRuns(t *testing.T) {
	reverify, _ := cases.ActionByName(cases.ActReverify)
	f := cases.CaseFacts{Kind: casekinds.CaseMonitorFlag, Flag: "checkin_refused", Running: true, PROpen: true, Head: "3d62afa",
		ReviewFindings: []string{"1006937116ea"}, Findings: []string{"1006937116ea"}}
	overrule := cases.Resolution{Action: cases.ActReverify, Overrule: true, Note: "the review's premise is wrong"}
	if got := reverify.Refusal(f, 3, overrule); got != "" {
		t.Errorf("the overrule on a running card's flag is refused: %q", got)
	}
	if got, want := reverify.Refusal(f, 3, cases.Resolution{Action: cases.ActReverify}), "`reverify` would do nothing on a monitor flag's ask: the card's run waits on none"; got != want {
		t.Errorf("a plain reverify on the flag: %q, want %q", got, want)
	}
	f.ReviewFindings = nil
	if got, want := reverify.Refusal(f, 3, overrule), "no review finding stands, so there is nothing to overrule"; got != want {
		t.Errorf("an overrule with no finding: %q, want %q", got, want)
	}
}
