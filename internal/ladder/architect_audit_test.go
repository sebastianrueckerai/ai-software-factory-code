package ladder_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// auditSystem is the audit's system text as the task gives it.
const auditSystem = `You are the architect of this project. A plan that switched structure rules off has ended. You audit what it left, and you say how the rules come back.

The part Plan says what the plan wanted and which rules it switched off. The part Cards lists its cards and the files each one changed. The decision log holds the decisions behind the rules. Read the code that the plan changed before you judge it.

Call the tool audit one time.
- rules: say what the structure rules must protect now, after this plan: which packages may import what, and what else must hold. Start from the rules that were off. Change a rule, add a rule or remove a rule where the plan changed what it protects. The card that switches the rules on writes this into the rule file. If a rule needs a kind the rule file cannot state, say so: the card may then change the rule program in .forgejo/layers.
- record: the record for the decision log: title, situation, decision, rules.
- rework: cards for code that the plan left in a bad state, each with a title and a brief. None if the state is good. At most five.

The audit stops nothing. The plan's cards are merged. Ask for rework only where the code now breaks what the new rules protect, or where the plan stopped half way.`

// rulesOnMain is the rule file on main with the plan's switch merged.
const rulesOnMain = "{\n  \"engine\": \"internal/factoryd\",\n  \"off\": {\n    \"structure/engine-importers\": [\n      \"t-root\"\n    ]\n  }\n}\n"

// auditWorld is architectWorld whose architect names the rule file, and a
// running plan t-root (issue 7) that switched structure/engine-importers
// off, on main when held, with two done cards, the first with its pull
// request of one file, merged now.
func auditWorld(t *testing.T, held bool) *world {
	t.Helper()
	w := architectWorld(t)
	w.reTree(func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		p.Architect = &policy.Architect{Rules: []string{"structure/*"}, File: ruleFile}
		tree.Projects[demoProject] = p
	})
	file := "{\n  \"engine\": \"internal/factoryd\",\n  \"off\": {}\n}\n"
	if held {
		file = rulesOnMain
	}
	w.fj.Commit(demoRepo, "main", "the rules", map[string]string{ruleFile: file})
	is := w.fj.AddIssue(demoRepo, w.fj.BotUser, "Board reader", "Move the board reader out of the engine.")
	w.task(planRoot, "running", func(k *kernel.Task) {
		k.Track, k.IssueNumber, k.Objective = policy.TrackPlan, is.Number, "Board reader\n\nMove the board reader out of the engine."
	})
	raw, err := json.Marshal(plans.Plan{Spec: &plans.Spec{Outcome: planOutcome, RulesOff: []string{engineRule}, RulesOffReason: planReason},
		Summary: "The reader moves first, then the board reads through it."})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.AddPlanRevision(t.Context(), planRoot, raw, "sum"); err != nil {
		t.Fatal(err)
	}
	w.fj.SetBranch(demoRepo, "card-a", w.fj.Branch(demoRepo, "main"))
	w.fj.Commit(demoRepo, "card-a", "the reader", map[string]string{"internal/board/reader.go": "package board\n"})
	pr := w.fj.AddPull(demoRepo, demoRepo, "card-a", "main", w.fj.BotUser, "Move the reader")
	w.task("t-a", "done", func(k *kernel.Task) {
		k.Source, k.Parent, k.PlanKey, k.PRNumber, k.Objective = kernel.SourcePlan, planRoot, "reader", pr.Number, "Move the reader\n\nMove it."
	})
	w.mergedAt("t-a", time.Now())
	w.task("t-b", "done", func(k *kernel.Task) {
		k.Source, k.Parent, k.PlanKey, k.Objective = kernel.SourcePlan, planRoot, "board", "Count the board's rows\n\nCount them."
	})
	w.repo()
	return w
}

// mergedAt records that card id's pull request merged at at.
func (w *world) mergedAt(id string, at time.Time) {
	w.t.Helper()
	if _, err := w.pg.Record(w.t.Context(), kernel.Event{TaskID: id, Repository: demoRepo, Kind: kernel.EventPullRequestMerged, At: at,
		Detail: map[string]any{"by": "factory"}}); err != nil {
		w.t.Fatal(err)
	}
}

// switchesOn are the plan root's switch cards that factoryd filed to
// switch its rules on again: all but t-switch, oldest first.
func (w *world) switchesOn() []kernel.Task {
	w.t.Helper()
	children, err := w.pg.TasksByParent(w.t.Context(), planRoot)
	if err != nil {
		w.t.Fatal(err)
	}
	return slices.DeleteFunc(children, func(k kernel.Task) bool { return k.Source != kernel.SourceRulesSwitch || k.ID == "t-switch" })
}

// finish ends task id final through the run's Finish.
func (w *world) finish(id, final string) {
	w.t.Helper()
	env := new(testsuite.WorkflowTestSuite).NewTestActivityEnvironment()
	w.r.RegisterActivities(env)
	if _, err := env.ExecuteActivity(stepnames.ActivityFinish, id, final, "the plan "+final); err != nil {
		w.t.Fatalf("finish %s: %v", id, err)
	}
}

// auditCards are the plan root's audit cards.
func (w *world) auditCards() []kernel.Task {
	w.t.Helper()
	children, err := w.pg.TasksByParent(w.t.Context(), planRoot)
	if err != nil {
		w.t.Fatal(err)
	}
	return slices.DeleteFunc(children, func(k kernel.Task) bool { return !factoryd.IsAuditCard(k) })
}

// closePlan closes the plan root as an approver's Close on the console
// does, its cards all ended.
func (w *world) closePlan() {
	w.t.Helper()
	w.exec(`UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, planRoot)
	if _, _, _, err := w.r.CloseHeldPlan(w.t.Context(), planRoot, "sebastian", "", true); err != nil {
		w.t.Fatalf("close the plan: %v", err)
	}
}

// A plan that holds rules off on main files one audit card when it
// closes, and when its root fails: the architect's card on the direct
// track below the plan's root, titled after the plan, started. A second
// end files none. The root's done files its cards and ends nothing.
func TestAPlanThatEndsWithRulesOffFilesItsAudit(t *testing.T) {
	for name, end := range map[string]func(w *world){
		"closed": func(w *world) { w.closePlan() },
		"failed": func(w *world) { w.finish(planRoot, "failed") },
	} {
		t.Run(name, func(t *testing.T) {
			w := auditWorld(t, true)
			end(w)
			audits := w.auditCards()
			if len(audits) != 1 {
				t.Fatalf("%d audit cards, want 1", len(audits))
			}
			a := audits[0]
			if title, _, _ := strings.Cut(a.Objective, "\n\n"); title != "Architecture audit: Board reader" || a.Track != policy.TrackDirect || !slices.Contains(w.wf.started, a.ID) {
				t.Errorf("audit card %+v, want the direct card titled after the plan, started", a)
			}
			w.finish(planRoot, "failed")
			if n := len(w.auditCards()); n != 1 {
				t.Errorf("%d audit cards after a second end, want 1", n)
			}
		})
	}
	w := auditWorld(t, true)
	w.finish(planRoot, "done")
	if n := len(w.auditCards()); n != 0 {
		t.Errorf("the root's done filed %d audit cards, want none", n)
	}
}

// The audit's work that ends failed or closed with no card to carry it
// on files the audit again; one a successor carries on files none. After
// three audits one card asks a human, naming the plan and the rules that
// are still off.
func TestAnAuditThatEndsIsFiledAgainAndThenAsksAHuman(t *testing.T) {
	w := auditWorld(t, true)
	w.closePlan()
	first := w.auditCards()[0]
	w.task(activityio.SuccessorID(first.ID), "running", func(k *kernel.Task) {
		k.Source, k.Parent, k.Objective = kernel.SourceSuccessor, planRoot, first.Objective
	})
	w.exec(`UPDATE tasks SET status = 'running' WHERE id = $1`, first.ID)
	w.finish(first.ID, "closed")
	if n := len(w.auditCards()); n != 1 {
		t.Fatalf("an audit a successor carries on filed again: %d audit cards", n)
	}
	w.exec(`UPDATE tasks SET status = 'running' WHERE id = $1`, activityio.SuccessorID(first.ID))
	w.finish(activityio.SuccessorID(first.ID), "failed")
	if n := len(w.auditCards()); n != 2 {
		t.Fatalf("%d audit cards after the successor failed, want 2", n)
	}
	for _, final := range []string{"closed", "failed"} {
		audits := w.auditCards()
		last := audits[len(audits)-1]
		w.exec(`UPDATE tasks SET status = 'running' WHERE id = $1`, last.ID)
		w.finish(last.ID, final)
	}
	if n := len(w.auditCards()); n != 3 {
		t.Fatalf("%d audit cards, want 3", n)
	}
	var human kernel.Task
	rows, err := w.pg.TasksByParent(t.Context(), planRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range rows {
		if k.Source == kernel.SourceRulesStuck {
			if human.ID != "" {
				t.Fatalf("two human cards")
			}
			human = k
		}
	}
	if human.Kind != "human" || !strings.Contains(human.Objective, `The audit of the plan "Board reader" ended 3 times, and these structure rules are still off for it: structure/engine-importers.`) {
		t.Fatalf("human card %+v", human)
	}
}

// A plan none of whose cards merged after its switch merged files no
// audit when it closes or its root fails: the code is as the rules left
// it. The merged switch is no card of the plan's work, and a card that
// merged before the switch changed nothing under the switched rules.
// factoryd opens the pull request that removes the plan's root from off,
// one line goes to the root's timeline, and once that pull request merges
// the rules are on and still no audit files.
func TestAPlanThatMergedNothingSwitchesItsRulesOnWithoutAnAudit(t *testing.T) {
	for name, tc := range map[string]struct {
		before bool
		end    func(w *world)
	}{
		"closed, only the switch merged":          {false, func(w *world) { w.closePlan() }},
		"failed, only the switch merged":          {false, func(w *world) { w.finish(planRoot, "failed") }},
		"closed, a card merged before the switch": {true, func(w *world) { w.closePlan() }},
	} {
		t.Run(name, func(t *testing.T) {
			w := auditWorld(t, true)
			w.exec(`DELETE FROM events WHERE task_id = 't-a'`)
			if tc.before {
				w.mergedAt("t-a", time.Now().Add(-2*time.Hour))
			}
			merged := time.Now().Add(-time.Hour)
			w.task("t-switch", "done", func(k *kernel.Task) {
				k.Source, k.Parent, k.Objective, k.FinishedAt = kernel.SourceRulesSwitch, planRoot, "Switch off structure rules for the plan Board reader\n\nThe switch.", &merged
			})
			w.mergedAt("t-switch", merged)
			tc.end(w)
			if n := len(w.auditCards()); n != 0 {
				t.Fatalf("%d audit cards, want none", n)
			}
			on := w.switchesOn()
			if len(on) != 1 || on[0].PRNumber == 0 {
				t.Fatalf("switches on %+v, want one with its pull request", on)
			}
			title, body, _ := strings.Cut(on[0].Objective, "\n\n")
			if title != "Switch on structure rules for the plan Board reader" || !strings.Contains(body, `The plan "Board reader" ended, and none of its cards merged, so no architect audits it.`) {
				t.Errorf("switch on %q", on[0].Objective)
			}
			pr := w.fj.Issue(demoRepo, on[0].PRNumber)
			head, _ := w.fj.File(pr.Pull.HeadRepo, pr.Pull.Head, ruleFile)
			want := "{\n  \"engine\": \"internal/factoryd\",\n  \"off\": {}\n}\n"
			if head != want {
				t.Errorf("the switch on's rule file\n%s\nwant\n%s", head, want)
			}
			tl, err := w.obj.Get(t.Context(), "sessions/"+planRoot+"/timeline.jsonl")
			if err != nil {
				t.Fatal(err)
			}
			line := `"step":"` + factoryd.StepRulesSwitchedOn + `"`
			if n := strings.Count(string(tl), line); n != 1 {
				t.Errorf("%d lines %s on the root's timeline, want 1:\n%s", n, line, tl)
			}
			w.fj.Commit(demoRepo, "main", "the switch on merged", map[string]string{ruleFile: want})
			w.exec(`UPDATE tasks SET status = 'merged', finished_at = now() WHERE id = $1`, on[0].ID)
			if err := w.r.EndCovered(t.Context(), on[0].ID, 7); err != nil {
				t.Fatal(err)
			}
			w.finish(planRoot, "failed")
			if n, k := len(w.auditCards()), w.switchesOn(); n != 0 || len(k) != 1 || k[0].Status != "done" {
				t.Errorf("after the switch on merged: %d audit cards, switches on %+v", n, k)
			}
		})
	}
}

// A card that merged and waits for its chain counts as merged before its
// merge is on record: the plan's failed root files the audit.
func TestACardThatWaitsForItsChainCountsAsMerged(t *testing.T) {
	w := auditWorld(t, true)
	w.exec(`DELETE FROM events WHERE task_id = 't-a'`)
	w.exec(`UPDATE tasks SET status = 'merged', finished_at = now() WHERE id = 't-b'`)
	w.finish(planRoot, "failed")
	if n, on := len(w.auditCards()), w.switchesOn(); n != 1 || len(on) != 0 {
		t.Errorf("%d audit cards, switches on %+v, want one audit and no switch on", n, on)
	}
}

// A switch on that ends failed is written again from main, three times in
// all. Then one card asks a human, naming the plan, and no audit files.
func TestASwitchOnThatFailsIsWrittenAgainAndThenAsksAHuman(t *testing.T) {
	w := auditWorld(t, true)
	w.exec(`DELETE FROM events WHERE task_id = 't-a'`)
	w.closePlan()
	on := w.switchesOn()[0]
	for try := 2; try <= 3; try++ {
		w.finish(on.ID, "failed")
		next, ok, err := w.pg.Task(t.Context(), plans.RetryID(on.ID))
		if err != nil || !ok || next.Source != kernel.SourceRulesSwitch || next.PRNumber == 0 || next.PRNumber == on.PRNumber {
			t.Fatalf("try %d: %+v (%v), want a new switch on with its own pull request", try, next, err)
		}
		on = next
	}
	w.finish(on.ID, "failed")
	if n := len(w.switchesOn()); n != 3 {
		t.Errorf("%d switches on, want 3", n)
	}
	children, err := w.pg.TasksByParent(t.Context(), planRoot)
	if err != nil {
		t.Fatal(err)
	}
	var humans []kernel.Task
	for _, k := range children {
		if k.Source == kernel.SourceRulesStuck {
			humans = append(humans, k)
		}
	}
	if len(humans) != 1 || humans[0].Kind != "human" ||
		!strings.Contains(humans[0].Objective, `The plan "Board reader" ended, and none of its cards merged. The pull request that switches its structure rules on again ended failed 3 times.`) {
		t.Fatalf("human cards %+v", humans)
	}
	if n := len(w.auditCards()); n != 0 {
		t.Errorf("%d audit cards, want none", n)
	}
}

// A switch that merges after its plan closed ends the plan's rules. No
// card of the plan ran with them off, as every card merged before the
// switch did: factoryd switches them on again, and no audit files.
func TestASwitchThatMergesAfterThePlanSwitchesTheRulesOnAgain(t *testing.T) {
	w := auditWorld(t, false)
	is := w.fj.AddIssue(demoRepo, w.fj.BotUser, "Switch off structure rules for the plan Board reader", "the switch")
	w.task("t-switch", "merged", func(k *kernel.Task) {
		k.Source, k.Parent, k.IssueNumber, k.Objective = kernel.SourceRulesSwitch, planRoot, is.Number, "Switch off structure rules for the plan Board reader\n\nThe switch."
	})
	w.closePlan()
	if n, on := len(w.auditCards()), w.switchesOn(); n != 0 || len(on) != 0 {
		t.Fatalf("before the switch merged: %d audit cards, switches on %+v, want none", n, on)
	}
	w.fj.Commit(demoRepo, "main", "the switch merged", map[string]string{ruleFile: rulesOnMain})
	w.mergedAt("t-switch", time.Now().Add(time.Minute))
	if err := w.r.EndCovered(t.Context(), "t-switch", 7); err != nil {
		t.Fatal(err)
	}
	if n, on := len(w.auditCards()), w.switchesOn(); n != 0 || len(on) != 1 {
		t.Errorf("after the switch merged: %d audit cards, switches on %+v, want none and one", n, on)
	}
}

// A plan whose rules never reached main files no audit: its open switch
// closes. A plan with no rules off files none either.
func TestAPlanWithoutRulesOnMainFilesNoAudit(t *testing.T) {
	w := auditWorld(t, false)
	is := w.fj.AddIssue(demoRepo, w.fj.BotUser, "Switch off structure rules for the plan Board reader", "the switch")
	w.task("t-switch", "in-review", func(k *kernel.Task) {
		k.Source, k.Parent, k.IssueNumber, k.Objective = kernel.SourceRulesSwitch, planRoot, is.Number, "Switch off structure rules for the plan Board reader\n\nThe switch."
	})
	w.closePlan()
	if n := len(w.auditCards()); n != 0 {
		t.Errorf("%d audit cards, want none", n)
	}
	if got := w.fj.Issue(demoRepo, is.Number); got.State != "closed" {
		t.Errorf("the switch's issue is %s, want it closed", got.State)
	}

	plain := auditWorld(t, false)
	plain.closePlan()
	if n := len(plain.auditCards()); n != 0 {
		t.Errorf("a plan with no rules off: %d audit cards, want none", n)
	}
}

// audit's arguments are refused with a line for each fault.
func TestAuditNamesEachFault(t *testing.T) {
	rec := `"record":{"title":"The board reads through its own part","situation":"s","decision":"d"}`
	rework := func(n int) string {
		var out []string
		for i := range n {
			out = append(out, fmt.Sprintf(`{"title":"Card %d","brief":"Do %d."}`, i, i))
		}
		return `"rework":[` + strings.Join(out, ",") + `]`
	}
	for name, c := range map[string]struct {
		args string
		want []string
	}{
		"whole":           {`{"rules":"r",` + rec + `}`, nil},
		"five rework":     {`{"rules":"r",` + rec + `,` + rework(5) + `}`, nil},
		"no rules":        {`{` + rec + `}`, []string{"rules: empty"}},
		"no record":       {`{"rules":"r"}`, []string{"record: empty"}},
		"an empty record": {`{"rules":"r","record":{"title":" ","situation":"","decision":""}}`, []string{"record.decision: empty", "record.situation: empty", "record.title: empty"}},
		"no file name":    {`{"rules":"r","record":{"title":"!!!","situation":"s","decision":"d"}}`, []string{`record.title: "!!!" gives the record no file name: use Latin letters or digits`}},
		"six rework":      {`{"rules":"r",` + rec + `,` + rework(6) + `}`, []string{"rework: 6 given, at most 5"}},
		"a rework without its words": {`{"rules":"r",` + rec + `,"rework":[{"title":"","brief":""}]}`,
			[]string{"rework[0].brief: empty", "rework[0].title: empty"}},
	} {
		if got := factoryd.ArchitectAuditCheck([]byte(c.args)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: faults\n%q\nwant\n%q", name, got, c.want)
		}
	}
}

// auditAnswer is a whole audit with one rework card.
const auditAnswer = `{"rules":"structure/engine-importers: only cmd/factoryd and the parts on top import the engine.",` +
	`"record":{"title":"The board reads through its own part","situation":"The plan moved the board reader out of the engine.","decision":"The console imports internal/board."},` +
	`"rework":[{"title":"Drop the engine's old board reader","brief":"Delete the reader the engine kept in internal/factoryd/board.go."}]}`

// Before the audit card's first session the architect audits the plan:
// its first request is the audit's system text, its six tools and the
// plan's material. Its answer becomes the card's brief, in its order and
// words, one card is filed for each rework, and the card goes on; its
// next session waits on no second audit.
func TestTheAuditBecomesTheCardsBrief(t *testing.T) {
	w := auditWorld(t, true)
	shared := strings.Replace(rulesOnMain, `"t-root"`, `"t-root",`+"\n      "+`"t-other"`, 1)
	w.fj.Commit(demoRepo, "main", "another plan", map[string]string{ruleFile: shared})
	w.closePlan()
	audit := w.auditCards()[0]
	stop, due, err := w.r.ArchitectStop(t.Context(), audit)
	want := `The plan "Board reader" ended, and these structure rules are off for it: structure/engine-importers.`
	if err != nil || !due || stop.Reason != want {
		t.Fatalf("stop %+v, %v, %v, want %q", stop, due, err, want)
	}
	w.gw.replies = []gwReply{{tool: factoryd.ArchitectAudit, args: auditAnswer}}
	c := w.awaitCase(w.trip(cases.TripInput{TaskID: audit.ID, Kind: stop.Kind, Reason: stop.Reason}).CaseID, cases.CaseResolved)
	if r := c.Resolution; r == nil || r.Action != cases.ActContinue || r.By != kernel.ArchitectDecider || r.Rung != 1 || c.StateKey != factoryd.ArchitectAuditKey {
		t.Fatalf("case %+v, resolution %+v", c, c.Resolution)
	}
	calls := w.gw.asked()
	if len(calls) != 1 {
		t.Fatalf("%d calls, want 1", len(calls))
	}
	first := calls[0]
	material := "Plan:\nBoard reader\n" + planOutcome + "\nRules off: structure/engine-importers. " + planReason +
		"\n\nCards:\nMove the reader: done: internal/board/reader.go +1 -0\nCount the board's rows: done: no changed files" +
		"\n\nRule file:\n" + strings.TrimSpace(shared) + "\n\nDecisions:\nnone\nCalls left 20;"
	switch {
	case first.system != auditSystem:
		t.Errorf("system text\n%s", first.system)
	case !strings.HasPrefix(first.last, material):
		t.Errorf("material\n%s\nwant it to open\n%s", first.last, material)
	case !reflect.DeepEqual(first.tools, []string{"read_file", "list_dir", "code_stats", "decision", "plan", "inspect", "audit"}):
		t.Errorf("tools %q", first.tools)
	case first.purpose != policy.PurposeArchitect || first.task != audit.ID || first.model != policy.Premium:
		t.Errorf("call on %s for %s under %s, want premium for the audit card under architect", first.model, first.task, first.purpose)
	}
	got, _, err := w.pg.Task(t.Context(), audit.ID)
	if err != nil {
		t.Fatal(err)
	}
	brief := "Architecture audit: Board reader\n\n" +
		"Switch the structure rules of the plan \"Board reader\" on again.\n\n" +
		"In architecture/layers.json, remove t-root from every list under \"off\", and remove a key whose list is then empty.\n\n" +
		"Write these rules into architecture/layers.json: change, add or remove rules so that the file states them, and give each new rule the number of the decision record below as its record:\n\nstructure/engine-importers: only cmd/factoryd and the parts on top import the engine.\n\n" +
		"Where the architect asks for a kind of rule that the rule file cannot state, change the rule program in .forgejo/layers so that it can, with its tests.\n\n" +
		"Add the decision record as a new file in architecture/decisions/ with the next free number at your branch's head and this content:\n\n" +
		"```\n# NNNN. The board reads through its own part\n\nDate: " + time.Now().UTC().Format(time.DateOnly) + "\nDecided by: the architect\nCase: " + fmt.Sprint(c.ID) +
		"\n\n## Situation\n\nThe plan moved the board reader out of the engine.\n\n## Decision\n\nThe console imports internal/board.\n\n## Rules\n\nNo rule changed.\n```\n\n" +
		"Run the check. It runs the rules that were off. Where a rule refuses code, fit the rule file to the architect's text. Change code only for a break of what that text protects.\n\n" +
		"structure/engine-importers stays off for another plan. The check does not run it yet."
	if got.Objective != brief {
		t.Errorf("brief\n%s\nwant\n%s", got.Objective, brief)
	}
	var reworks []string
	rows, err := w.pg.DB().QueryContext(t.Context(), `SELECT objective, track FROM tasks WHERE source = $1`, kernel.SourceRework)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var objective, track string
		if err := rows.Scan(&objective, &track); err != nil {
			t.Fatal(err)
		}
		reworks = append(reworks, track+": "+objective)
	}
	rows.Close()
	if want := []string{"direct: Rework: Drop the engine's old board reader\n\nDelete the reader the engine kept in internal/factoryd/board.go."}; !slices.Equal(reworks, want) {
		t.Errorf("rework cards %q, want %q", reworks, want)
	}
	if _, due, err := w.r.ArchitectStop(t.Context(), got); err != nil || due {
		t.Errorf("a second audit is due (%v)", err)
	}
}

// A record whose text holds a run of backticks sits in a fence one
// backtick longer, in the audit card's brief and in an architect's plan,
// so its text cannot end the fence.
func TestARecordWithBackticksKeepsItsFence(t *testing.T) {
	d := codehealth.Decision{Title: "T", Date: time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC), DecidedBy: kernel.ArchitectDecider, Case: "4",
		Situation: "S.", Decision: "Wrap it as ```go\nx\n``` and stop.", Rules: "R."}
	record := "````\n# NNNN. T\n\nDate: 2026-12-18\nDecided by: the architect\nCase: 4\n\n## Situation\n\nS.\n\n## Decision\n\nWrap it as ```go\nx\n``` and stop.\n\n## Rules\n\nR.\n````"
	if got := factoryd.ArchitectAuditBrief("P", ruleFile, "t-root", "rules", d, nil); !strings.Contains(got, "this content:\n\n"+record+"\n\nRun the check.") {
		t.Errorf("audit brief\n%s\nwant the record\n%s", got, record)
	}
	d.Number = 7
	record = strings.Replace(record, "NNNN", "0007", 1)
	if got := factoryd.ArchitectPlanSpec("Spec.", engineRule, d, "Card", "Brief."); !strings.Contains(got, "this content:\n\n"+record+"\n\nLast card of this plan: Card.") {
		t.Errorf("plan spec\n%s\nwant the record\n%s", got, record)
	}
}

// The part Cards of the audit's material holds at most 24 KiB: the lines
// that fit, and a last line that counts the cards left out, those it cut
// and those the read left out before. Lines of 1018 bytes and their
// newlines fit 24 times in 24 KiB less 32 bytes kept for the last line.
func TestTheAuditsCardsStayUnder24KiB(t *testing.T) {
	m := factoryd.ArchitectAuditMaterial{MoreCards: 5}
	for range 60 {
		m.Cards = append(m.Cards, factoryd.ArchitectAuditCard{Title: strings.Repeat("t", 994), State: "done"})
	}
	line := strings.Repeat("t", 994) + ": done: no changed files"
	want := "Cards:\n" + strings.Repeat(line+"\n", 24) + "and 41 more cards\n\nRule file:"
	if got := factoryd.ArchitectAuditStatement(m); !strings.Contains(got, want) {
		t.Errorf("statement\n%s\nwant the part Cards of %d bytes", got, len(want))
	}
}

// An audit that never comes hands the card to a human with the plan's
// title and its rules as the statement.
func TestNoAuditGoesToTheHuman(t *testing.T) {
	w := auditWorld(t, true)
	w.closePlan()
	audit := w.auditCards()[0]
	stop, _, err := w.r.ArchitectStop(t.Context(), audit)
	if err != nil {
		t.Fatal(err)
	}
	w.gw.replies = []gwReply{{tool: factoryd.ArchitectAudit, args: `{}`}, {tool: factoryd.ArchitectAudit, args: `{}`}}
	c := w.awaitCase(w.trip(cases.TripInput{TaskID: audit.ID, Kind: stop.Kind, Reason: stop.Reason}).CaseID, cases.CaseAtHuman)
	face := w.faceOf(c)
	if face["ask"] != "The architect gave no audit of the plan's end. How should this card switch the plan's structure rules on again?" ||
		cases.FactString(c, "reason") != `The plan "Board reader" ended, and these structure rules are off for it: structure/engine-importers.` {
		t.Errorf("face %v of case %+v", face, c.Facts)
	}
	if s := w.stepsOfRung(c.ID, 1); s.Actor != kernel.ArchitectDecider || !strings.HasPrefix(s.Found, "the architect's audits were refused twice: ") {
		t.Errorf("the architect's step %+v", s)
	}
}

// On the audit card and its successors the case step's answers are keep
// and ask: change, propose and an option that changes are refused by name.
func TestDecideOnTheAuditCardKeepsOrAsks(t *testing.T) {
	on := factoryd.ArchitectScope{Audit: true}
	for name, c := range map[string]struct {
		args string
		want []string
	}{
		"keep":   {`{"answer":"keep","advice":"` + keepAdvice + `"}`, nil},
		"change": {`{"answer":"change","spec":"` + spec20 + `",` + record + `}`, []string{"answer: change is no answer on this card: it sets the plan's rules anew, answer keep with advice, or ask"}},
		"propose": {`{"answer":"propose","question":"Should the reader move?","situation":"s","numbers":"none","options":[` + option("Keep", "keep", `,"advice":"`+keepAdvice+`"`) + "," + option("End", "close", "") + `],"recommended":1,"reason":"r"}`,
			[]string{"answer: propose is no answer on this card: it sets the plan's rules anew, answer keep with advice, or ask"}},
		"an option that changes": {`{"answer":"ask","question":"Should the reader move?","situation":"s","numbers":"none","options":[` + option("Keep", "keep", `,"advice":"`+keepAdvice+`"`) + "," + option("Move", "change", `,"spec":"`+spec20+`",`+record) + `],"missing":"m"}`,
			[]string{"options[1].action: change is no option on this card: it sets the plan's rules anew, offer keep or close"}},
	} {
		if got := factoryd.ArchitectCheck([]byte(c.args), on); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: faults\n%q\nwant\n%q", name, got, c.want)
		}
	}
}
