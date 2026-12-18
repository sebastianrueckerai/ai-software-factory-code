package ladder_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const (
	planRoot    = "t-root"
	ruleFile    = "architecture/layers.json"
	planReason  = "The board reader moves out of the engine."
	planOutcome = "The board reads its rows through a part of its own, and the engine keeps no reader."
)

// planWorld is architectWorld whose architect names the rule file, which
// main holds with structure/pg-name off for the plan root, and a running
// plan t-root (issue 7) whose newest revision switches off
// structure/engine-importers, with one more card beside the one a test
// makes.
func planWorld(t *testing.T, outcome string) *world {
	t.Helper()
	w := architectWorld(t)
	w.reTree(func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		p.Architect = &policy.Architect{Rules: []string{"structure/*"}, File: ruleFile}
		tree.Projects[demoProject] = p
	})
	w.fj.Commit(demoRepo, "main", "the rules", map[string]string{ruleFile: "{\n  \"off\": {\"structure/pg-name\": [\"" + planRoot + "\"]}\n}\n"})
	w.task(planRoot, "running", func(k *kernel.Task) {
		k.Track, k.IssueNumber, k.Objective = policy.TrackPlan, 7, "Board reader\n\nMove the board reader out of the engine."
	})
	p := plans.Plan{Spec: &plans.Spec{Outcome: outcome, RulesOff: []string{engineRule}, RulesOffReason: planReason},
		Summary: "The reader moves first, then the board reads through it."}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.AddPlanRevision(t.Context(), planRoot, raw, "sum"); err != nil {
		t.Fatal(err)
	}
	w.task("t-other", "done", func(k *kernel.Task) {
		k.Source, k.Parent, k.PlanKey, k.Objective = kernel.SourcePlan, planRoot, "reader", "Move the reader\n\nMove it."
	})
	return w
}

// planCard is architectCard as the card reader of the plan.
func (w *world) planCard(id string) kernel.Task {
	w.t.Helper()
	task := w.task(id, "running", func(k *kernel.Task) {
		k.Objective, k.BudgetEUR = "Count the skipped rows\n\nThe importer skips rows without a date. Count them on the board.", 2
		k.Source, k.Parent, k.PlanKey = kernel.SourcePlan, planRoot, "board"
	})
	w.refuse(id, engineRule, 2)
	return task
}

// A card inside a plan gives the architect the part Plan after Card: the
// plan's title, its outcome cut at 80 words, and the rules off, the
// spec's and main's, with the spec's reason. The tool plan reads the whole
// plan: its spec and one line for each card.
func TestTheArchitectSeesThePlan(t *testing.T) {
	words := make([]string, 90)
	for i := range words {
		words[i] = fmt.Sprintf("w%d", i+1)
	}
	w := planWorld(t, strings.Join(words, " "))
	task := w.planCard("t-board")
	w.gw.replies = []gwReply{{tool: "plan", args: `{}`}, decide(`{"answer":"keep","advice":"` + keepAdvice + `"}`)}
	w.awaitCase(w.tripArchitect(task).CaseID, cases.CaseResolved)
	calls := w.gw.asked()
	wantPart := "\n\nPlan:\nBoard reader\n" + strings.Join(words[:80], " ") + "\nRules off: structure/engine-importers, structure/pg-name. " + planReason + "\n\nChange:\n"
	if !strings.Contains(calls[0].last, "Card:\nCount the skipped rows\n\nThe importer skips rows without a date. Count them on the board."+wantPart) {
		t.Errorf("the first request lacks\n%s\nin\n%s", wantPart, calls[0].last)
	}
	wantTool := "tool plan {} answered:\nPlan \"Board reader\", #7, running\nSpec: " + strings.Join(words, " ") +
		"\nSummary: The reader moves first, then the board reads through it.\nRules off: structure/engine-importers, structure/pg-name. " + planReason +
		"\nCards:\nCount the skipped rows: running\nMove the reader: done\n"
	if conv := calls[len(calls)-1].last; !strings.Contains(conv, wantTool) {
		t.Errorf("the conversation lacks\n%s\nin\n%s", wantTool, conv)
	}
}

// A card outside any plan carries no part Plan, and its tool plan says
// so.
func TestACardOutsideAPlanHasNoPlan(t *testing.T) {
	w := architectWorld(t)
	task := w.architectCard("t-alone")
	w.gw.replies = []gwReply{{tool: "plan", args: `{}`}, decide(`{"answer":"keep","advice":"` + keepAdvice + `"}`)}
	w.awaitCase(w.tripArchitect(task).CaseID, cases.CaseResolved)
	calls := w.gw.asked()
	if strings.Contains(calls[0].last, "Plan:") {
		t.Errorf("the first request of a card outside a plan holds a part Plan:\n%s", calls[0].last)
	}
	if !strings.Contains(calls[len(calls)-1].last, "tool plan {} answered:\ntool error: this card belongs to no plan\n") {
		t.Errorf("the plan tool outside a plan:\n%s", calls[len(calls)-1].last)
	}
}

// Inside a plan, decide's change carries its reason alone: a spec, a
// record, a missing reason or one of two sentences are refused by name,
// and so is an option of a human that changes the architecture.
func TestDecideInsideAPlanNamesEachFault(t *testing.T) {
	for name, c := range map[string]struct {
		args string
		want []string
	}{
		"the reason":          {`{"answer":"change","reason":"` + planReason + `"}`, nil},
		"no reason":           {`{"answer":"change"}`, []string{"reason: missing: say in one sentence why the plan must break the rule"}},
		"two sentences":       {`{"answer":"change","reason":"The reader moves. The board follows."}`, []string{"reason: more than one sentence, give one"}},
		"a spec and a record": {`{"answer":"change","reason":"r","spec":"` + spec20 + `",` + record + `}`, []string{"spec: inside a plan, give no spec: give the reason in one sentence", "record: inside a plan, give no record: the audit at the plan's end writes it"}},
		"an option that changes": {`{"answer":"propose","question":"Should the reader move?","situation":"s","numbers":"none","options":[` + option("Keep", "keep", `,"advice":"`+keepAdvice+`"`) + "," + option("Move", "change", `,"spec":"`+spec20+`",`+record) + `],"recommended":1,"reason":"r"}`,
			[]string{"options[1].action: inside a plan, change is no option for a human: answer change yourself with its reason, or offer keep or close"}},
	} {
		if got := factoryd.ArchitectCheck([]byte(c.args), factoryd.ArchitectScope{InPlan: true}); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: faults\n%q\nwant\n%q", name, got, c.want)
		}
	}
}

// change inside a plan closes no card and starts no plan: factoryd opens
// the second switch for the rule, the card waits on its card in
// waiting-deps, and once it merged the card goes on with the architect's
// note among its settled answers.
func TestChangeInsideAPlanSwitchesTheRuleOffAndTheCardGoesOn(t *testing.T) {
	ctx := context.Background()
	w := planWorld(t, planOutcome)
	w.repo()
	task := w.planCard("t-board")
	w.gw.replies = []gwReply{decide(`{"answer":"change","reason":"` + planReason + `"}`)}
	out := w.tripArchitect(task)
	await(t, "the architect's step to end", func() bool { return w.stepsOfRung(out.CaseID, 1).Outcome != cases.StepInProgress })
	c := w.caseByID(out.CaseID)
	if c.Status != cases.CaseOpen {
		t.Fatalf("case %s, want it open while the card waits: %+v", c.Status, w.steps(c.ID))
	}
	var sw kernel.Task
	children, err := w.pg.TasksByParent(ctx, planRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range children {
		if k.Source == kernel.SourceRulesSwitch {
			sw = k
		}
	}
	if sw.ID == "" || sw.PRNumber == 0 {
		t.Fatalf("no switch card among %+v", children)
	}
	var poked bool
	for _, e := range w.eventRows(kernel.EventCardFiled) {
		poked = poked || e["poke"] == `The plan "Board reader" switches off structure rules: structure/engine-importers.`
	}
	if !poked {
		t.Errorf("no inbox line of the switch among %v", w.eventRows(kernel.EventCardFiled))
	}
	pr := w.fj.Issue(demoRepo, sw.PRNumber)
	head, _ := w.fj.File(pr.Pull.HeadRepo, pr.Pull.Head, ruleFile)
	want := "{\n  \"off\": {\n    \"structure/engine-importers\": [\n      \"t-root\"\n    ],\n    \"structure/pg-name\": [\n      \"t-root\"\n    ]\n  }\n}\n"
	if head != want {
		t.Errorf("the switch's rule file\n%s\nwant\n%s", head, want)
	}
	tl, err := w.obj.Get(ctx, "sessions/"+planRoot+"/timeline.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if got := factoryd.ArchitectRulesOf(tl); !slices.Equal(got, []string{engineRule}) {
		t.Errorf("the plan holds the architect's rules %q, want %s", got, engineRule)
	}
	deps, err := w.pg.Dependencies(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(deps, func(d plans.Dependency) bool { return d.TaskID == sw.ID }) {
		t.Errorf("the card waits on %+v, not on the switch %s", deps, sw.ID)
	}
	var status string
	if err := w.queryRow(`SELECT status FROM tasks WHERE id = $1`, task.ID).Scan(&status); err != nil || status != "waiting-deps" {
		t.Errorf("the card is %s (%v), want waiting-deps", status, err)
	}
	var closed, plansFiled int
	if err := w.queryRow(`SELECT count(*) FILTER (WHERE status = 'closed'), count(*) FILTER (WHERE source = 'architect') FROM tasks`).Scan(&closed, &plansFiled); err != nil {
		t.Fatal(err)
	}
	if closed != 0 || plansFiled != 0 {
		t.Errorf("%d cards closed and %d plans of the architect filed, want none", closed, plansFiled)
	}

	reopen := func() cases.TripOutcome {
		return w.trip(cases.TripInput{TaskID: task.ID, Kind: c.Kind, StateKey: c.StateKey, Reason: cases.FactString(c, "reason")})
	}
	reopen()
	if c := w.caseByID(c.ID); c.Status != cases.CaseOpen {
		t.Fatalf("the case ended %s before the switch merged", c.Status)
	}
	w.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, sw.ID)
	reopen()
	c = w.caseByID(c.ID)
	note := "The architect switched off structure/engine-importers for this plan: " + planReason
	if r := c.Resolution; c.Status != cases.CaseResolved || r == nil || r.Action != cases.ActContinue || r.By != kernel.ArchitectDecider || r.Rung != 1 || !strings.Contains(r.Reason, note) {
		t.Fatalf("case %s, resolution %+v, want the architect's continue with the note", c.Status, c.Resolution)
	}
	ofCard, err := w.pg.CasesOf(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	answers, _, _ := factoryd.AnswersFrom(nil, nil, ofCard)
	if len(answers) != 1 || !strings.Contains(answers[0], note) {
		t.Errorf("the next session's answers %q lack the note", answers)
	}
}

// A switch that closes before it merged hands the case to a human.
func TestAClosedSwitchHandsTheCaseUp(t *testing.T) {
	w := planWorld(t, planOutcome)
	w.repo()
	task := w.planCard("t-board")
	w.gw.replies = []gwReply{decide(`{"answer":"change","reason":"` + planReason + `"}`)}
	out := w.tripArchitect(task)
	await(t, "the architect's step to end", func() bool { return w.stepsOfRung(out.CaseID, 1).Outcome != cases.StepInProgress })
	c := w.caseByID(out.CaseID)
	w.exec(`UPDATE tasks SET status = 'closed', finished_at = now() WHERE source = $1`, kernel.SourceRulesSwitch)
	w.trip(cases.TripInput{TaskID: task.ID, Kind: c.Kind, StateKey: c.StateKey, Reason: cases.FactString(c, "reason")})
	if c := w.caseByID(c.ID); c.Status != cases.CaseAtHuman {
		t.Fatalf("case %s, want it at the human: %+v", c.Status, w.steps(c.ID))
	}
}

// The tool plan cuts its answer at 24 KiB, as read_file cuts a read.
func TestThePlanToolCutsALongPlan(t *testing.T) {
	w := planWorld(t, planOutcome)
	raw, err := json.Marshal(plans.Plan{Spec: &plans.Spec{Outcome: planOutcome, RulesOff: []string{engineRule}, RulesOffReason: planReason},
		Summary: strings.Repeat("a", 30000)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.AddPlanRevision(t.Context(), planRoot, raw, "sum2"); err != nil {
		t.Fatal(err)
	}
	task := w.planCard("t-board")
	w.gw.replies = []gwReply{{tool: "plan", args: `{}`}, decide(`{"answer":"keep","advice":"` + keepAdvice + `"}`)}
	w.awaitCase(w.tripArchitect(task).CaseID, cases.CaseResolved)
	calls := w.gw.asked()
	conv := calls[len(calls)-1].last
	head := "tool plan {} answered:\nPlan \"Board reader\", #7, running\nSpec: " + planOutcome + "\nSummary: "
	i := strings.Index(conv, head)
	if i < 0 || !strings.Contains(conv[i:], "…\nthe plan is cut at 24576 bytes\n") {
		t.Fatalf("the plan tool's long answer:\n%s", conv)
	}
}
