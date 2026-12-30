package ladder_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// Card #3108 stood at its session cap with round 3's two findings open. A
// human's "Overrule the review" ends both: a finding_answer step each,
// overruled, with the human's reason, so no finding of the card stays open
// for the next review. The project agent's overrule is refused: only a
// human ends a finding.
func TestAHumansOverruleEndsTheReviewsFindings(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	issue := w.fj.AddIssue(demoRepo, "factory-agent", "Look into the alert 5xx rate above 5 % on factory-gateway", "work")
	w.task("t-3108", "waiting-human", func(c *kernel.Task) { c.BudgetEUR = 5; c.IssueNumber = issue.Number; c.PRNumber = 3113 })
	a := "cmd/fake-provider/main.go: the change adds fake answers (proof judgment, field repair) and nothing for the card's fault."
	b := "Reproduction command: it starts the fake provider on 127.0.0.1:18099 and posts two tool answers to it."
	line, _ := json.Marshal(map[string]any{"step": "model_review", "commit": "1b4e70e", "verdict": "concerns", "findings": []string{a, b}, "round": 3, "pr": 3113})
	if err := w.obj.Put(ctx, "sessions/t-3108/timeline.jsonl", append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	c := w.tripCapCase("t-3108")
	w.exec(`UPDATE cases SET facts = facts || '{"head":"1b4e70e"}'::jsonb WHERE id = $1`, c.ID)
	const why = "The review's premise is wrong: the load test project's models go to the scripted provider."
	overrule := cases.Resolution{Action: cases.ActReverify, Overrule: true, Note: why}
	if _, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-3108", CaseID: c.ID, By: kernel.ChatUser, Rung: 2, Res: overrule}); err == nil || !strings.Contains(err.Error(), "Only a human overrules the review.") {
		t.Fatalf("the project agent's overrule: %v, want it refused", err)
	}
	w.act(factoryd.ActInput{TaskID: "t-3108", CaseID: c.ID, By: "controller", Rung: 3, Res: overrule})
	tl, err := w.obj.Get(ctx, "sessions/t-3108/timeline.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var got []factoryd.FindingAnswerStep
	for _, l := range strings.Split(strings.TrimSpace(string(tl)), "\n") {
		var s struct {
			Step string `json:"step"`
			factoryd.FindingAnswerStep
		}
		if json.Unmarshal([]byte(l), &s) == nil && s.Step == factoryd.StepFindingAnswer {
			got = append(got, s.FindingAnswerStep)
		}
	}
	if len(got) != 2 {
		t.Fatalf("%d finding_answer steps, want one per finding: %s", len(got), tl)
	}
	for i, text := range []string{a, b} {
		if s := got[i]; s.Finding != carddigest.FindingID(text) || s.Text != text || s.Answer != factoryd.FindingOverruled || s.By != "controller" || s.Why != why {
			t.Errorf("step %d = %+v, want %s overruled by controller", i, s, carddigest.FindingID(text))
		}
	}
	if order, _ := factoryd.ReviewFindingsOf(tl); len(order) != 0 {
		t.Errorf("open findings after the overrule: %v, want none", order)
	}
}

// A monitor flag of a card whose review findings stand offers the overrule
// beside its own answers: card #3108's two unjudged-session notices
// reached a human, who could only press "It is fine, go on".
func TestAFlagOfACardWithOpenFindingsOffersTheOverrule(t *testing.T) {
	open := cases.Facts{CaseFacts: cases.CaseFacts{Kind: casekinds.CaseMonitorFlag, Flag: "checkin_cut", ReviewFindings: []string{"1006937116ea"}}}
	if got, want := factoryd.FlagFaces["checkin_cut"].Answers(open), []string{cases.ActSettle + "/" + cases.VariantNoted, cases.ActReverify + "/" + cases.VariantOverrule, cases.ActNote}; !slices.Equal(got, want) {
		t.Errorf("the flag's answers %q, want %q", got, want)
	}
	open.ReviewFindings = nil
	if got, want := factoryd.FlagFaces["checkin_cut"].Answers(open), []string{cases.ActSettle + "/" + cases.VariantNoted, cases.ActNote}; !slices.Equal(got, want) {
		t.Errorf("the flag's answers with no finding %q, want %q", got, want)
	}
}

// The flag on the plan's tests that failed or were not found on two
// versions names in its story each test that was not found, and offers the
// replan.
func TestTheFlagOnTestsTwiceRedNamesTheOnesNotFound(t *testing.T) {
	face := factoryd.FlagFaces["opened_proof_red_twice"]
	for _, tc := range []struct{ detail, ask, happened string }{
		{"t_a", "A test of the plan failed on two versions of this card's work.", ""},
		{"faq: no test faq_five was found in ./...", "The test of one of the plan's promises was not found on two versions of this card's work.",
			"On two versions: faq: no test faq_five was found in ./..."},
		{"faq: no test faq_five was found in ./x; links: no test links_b was found in ./x", "The tests of 2 of the plan's promises were not found on two versions of this card's work.",
			"On two versions: faq: no test faq_five was found in ./x; links: no test links_b was found in ./x"},
		{"faq: no test faq_five was found in ./x, and its run ended with: error: faq_five can never run", "The test of one of the plan's promises was not found on two versions of this card's work.",
			"On two versions: faq: no test faq_five was found in ./x, and its run ended with: error: faq_five can never run"},
		{"faq: no test faq_five was found in ./x; t_a", "Tests of the plan failed or were not found on two versions of this card's work.",
			"On two versions: faq: no test faq_five was found in ./x"},
	} {
		f := cases.Facts{CaseFacts: cases.CaseFacts{Kind: casekinds.CaseMonitorFlag, Flag: "opened_proof_red_twice"},
			Case: cases.Case{Kind: casekinds.CaseMonitorFlag, Facts: map[string]any{"flag": "opened_proof_red_twice", "detail": tc.detail}}}
		if got := face.Ask(f); !strings.HasPrefix(got, tc.ask+" ") {
			t.Errorf("%s: ask %q, want it to start %q", tc.detail, got, tc.ask)
		}
		if got := face.Story(f).Happened; tc.happened != "" && got != tc.happened {
			t.Errorf("%s: story %q, want %q", tc.detail, got, tc.happened)
		}
		if got, want := face.Why(f), "A test that fails twice may test the wrong thing, and one not found twice was not written or has a name its suite's runner can never find."; got != want {
			t.Errorf("why %q, want %q", got, want)
		}
	}
}

// The judge of that flag reads right under the question what the run of
// each test that was not found ended with.
func TestTheJudgeReadsWhyATestWasNotFoundFirst(t *testing.T) {
	w := newWorld(t)
	c := cases.Case{Kind: casekinds.CaseMonitorFlag, Problem: "p", Facts: map[string]any{"flag": "opened_proof_red_twice",
		"detail": "faq: no test faq_five was found in ./x, and its run ended with: faq_five can never run in ./x; t_a"}}
	const want = "p\nOn two versions: faq: no test faq_five was found in ./x, and its run ended with: faq_five can never run in ./x\nMoney: "
	if got := w.r.RungStatement(c, cases.CaseFacts{}, "", nil, 1); !strings.HasPrefix(got, want) {
		t.Errorf("the statement %q, want it to start %q", got, want)
	}
}

// The findings-repeated ask on a disputed finding says what it asks about:
// the review kept a finding that was refuted, and a human decides.
func TestTheDisputedFindingsAskSaysTheModelsDisagree(t *testing.T) {
	face := factoryd.CaseFaces[casekinds.CaseFindingsRepeated]
	f := cases.Facts{Case: cases.Case{Kind: casekinds.CaseFindingsRepeated, Facts: map[string]any{cases.FactDisputed: []any{"5138a4cefdf2"}}}}
	if got, want := face.Ask(f), "The review kept a finding that was refuted with evidence. How should the card go on?"; got != want {
		t.Errorf("ask %q, want %q", got, want)
	}
	if got, want := face.Why(f), "The review and the refutation's evidence disagree, and only a human decides between them."; got != want {
		t.Errorf("why %q, want %q", got, want)
	}
	if got, want := face.Ask(cases.Facts{}), "The review keeps raising the same findings. How should the card go on?"; got != want {
		t.Errorf("the repeat's ask %q, want %q", got, want)
	}
}

// At full auto the project agent answers the cases of a card whose review
// findings stand, and a finding it holds wrong it refutes in the same
// answer, as rung 1 does: Act reads each evidence on the case's tools and
// stores the refutation as a finding_answer step by the project agent, for
// the next review to judge. A refutation of an id that is no open review
// finding is refused with the open ids named and stores nothing.
func TestTheProjectAgentRefutesAReviewFindingInItsAnswer(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	issue := w.fj.AddIssue(demoRepo, "factory-agent", "Look into the alert 5xx rate above 5 % on factory-gateway", "work")
	w.task("t-3108", "waiting-human", func(c *kernel.Task) { c.BudgetEUR = 5; c.IssueNumber = issue.Number; c.PRNumber = 3113 })
	a := "cmd/fake-provider/main.go: the change adds fake answers (proof judgment, field repair) and nothing for the card's fault."
	line, _ := json.Marshal(map[string]any{"step": "model_review", "commit": "1b4e70e", "verdict": "concerns", "findings": []string{a}, "round": 3, "pr": 3113})
	if err := w.obj.Put(ctx, "sessions/t-3108/timeline.jsonl", append(line, '\n')); err != nil {
		t.Fatal(err)
	}
	c := w.openCase(casekinds.CaseSessionCap, "t-3108", "the card used its sessions")
	w.exec(`UPDATE cases SET facts = facts || '{"head":"1b4e70e"}'::jsonb WHERE id = $1`, c.ID)
	id := carddigest.FindingID(a)
	refutation := func(finding string) answers.Refutation {
		return answers.Refutation{Finding: finding, Evidence: []answers.CheckEvidence{{Kind: "step", Step: 1}},
			Why: "The card was filed for the load test project, whose models go to the scripted provider."}
	}
	note := cases.Resolution{Action: cases.ActNote, Note: "The review's premise is wrong."}
	_, err := w.r.Act(ctx, factoryd.ActInput{TaskID: "t-3108", CaseID: c.ID, By: kernel.ChatUser, Rung: 2, Res: note, Refutations: []answers.Refutation{refutation("0123456789ab")}})
	if want := `refutations: "0123456789ab" is the id of no open review finding of this card. The open ones are ` + id; err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("a refutation of no open finding: %v, want it refused naming %s", err, id)
	}
	w.act(factoryd.ActInput{TaskID: "t-3108", CaseID: c.ID, By: kernel.ChatUser, Rung: 2, Res: note, Refutations: []answers.Refutation{refutation(id)}})
	tl, err := w.obj.Get(ctx, "sessions/t-3108/timeline.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var got []factoryd.FindingAnswerStep
	for _, l := range strings.Split(strings.TrimSpace(string(tl)), "\n") {
		var s struct {
			Step string `json:"step"`
			factoryd.FindingAnswerStep
		}
		if json.Unmarshal([]byte(l), &s) == nil && s.Step == factoryd.StepFindingAnswer {
			got = append(got, s.FindingAnswerStep)
		}
	}
	if len(got) != 1 || got[0].Finding != id || got[0].Answer != factoryd.FindingRefuted || got[0].By != kernel.ChatUser ||
		len(got[0].Read) != 1 || !strings.HasPrefix(got[0].Read[0], fmt.Sprintf("#%d step 1 of", issue.Number)) {
		t.Fatalf("finding answers %+v; want one refutation of %s by %s with the card's step 1 as code read it", got, id, kernel.ChatUser)
	}
}
