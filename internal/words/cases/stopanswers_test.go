package cases_test

import (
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
// continue at any rung, so its budget bounds its runs; a close still ends
// it.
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
