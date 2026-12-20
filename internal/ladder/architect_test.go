package ladder_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

const (
	engineRule    = "structure/engine-importers"
	engineRefusal = "structure/engine-importers: only the groups engine_imports and parts_on_top of architecture/layers.json import the engine (decision 0001). " +
		"Import the part that holds the name, or move the name down to it.\n  internal/console imports internal/factoryd"
	// architectSystem is the architect's system text as the task gives it.
	architectSystem = `You are the architect of this project. A change broke a structure rule, and the working agent could not correct it within the rule. You decide what happens now.

A structure rule protects one decision about the architecture. The decision log holds those decisions with their reasons. Read the record behind the rule before you judge the rule. Read the code that the change touches before you judge the change.

A card can belong to a plan. The part Plan says what the plan wants and which rules it switched off. The tool plan gives the whole plan. A plan that changes the architecture on purpose is no accident: judge the card against what its plan wants.

Call the tool decide one time. It has four answers.
- keep: the rule is right for this card. Tell the working agent where its code belongs so that the rule holds: name packages and files. At most 150 words.
- change: the architecture must change. Inside a plan, give the reason in one sentence: the rule is then off for the rest of the plan, and the audit at the plan's end sets it anew. Outside a plan, write the spec of the change and the record for the decision log.
- propose: the architecture must change, and the change is too large to start before a human agrees.
- ask: you are not sure.

For propose and ask, a human decides from your card alone. Give the question in one sentence, the situation, the numbers that matter, two to four options, and your recommendation. If you cannot recommend one, say which information is missing.

Change the architecture only if the rule now costs more than it protects. One card that wants one import does not show that. A rule that refuses many cards does, and so do files in two packages that change together in most commits.`
)

// architectWorld is the ladder's world whose demo project has an architect
// for every structure rule and a plan track, with the refusals stored.
func architectWorld(t *testing.T) *world {
	t.Helper()
	w := newWorldFor(t, func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		p.Architect = &policy.Architect{Rules: []string{"structure/*"}, File: "architecture/layers.json"}
		tree.Projects[demoProject] = p
		proc := tree.Processes["maintenance"]
		proc.Tracks.Plan = &policy.Track{Class: policy.ClassCoder, Plan: &policy.PlanShape{MinCards: 1, MaxCards: 12}}
		tree.Processes["maintenance"] = proc
	})
	w.cfg.Health = codehealth.NewStore(w.pg.DB())
	w.r = w.build(w.pg, w.kube)
	w.repo()
	return w
}

// refuse stores n refusals of rule for card taskID, each a session's.
func (w *world) refuse(taskID, rule string, n int) {
	w.t.Helper()
	for range n {
		if err := w.cfg.Health.AddRefusals(w.t.Context(), taskID, demoRepo, "session", "", time.Now(),
			[]codehealth.StructureRefusal{{Rule: rule, Text: strings.Replace(engineRefusal, engineRule, rule, 1)}}); err != nil {
			w.t.Fatal(err)
		}
	}
}

// architectCard is a running card with its brief that met rule twice.
func (w *world) architectCard(id string) kernel.Task {
	w.t.Helper()
	task := w.task(id, "running", func(k *kernel.Task) {
		k.Objective, k.BudgetEUR = "Count the skipped rows\n\nThe importer skips rows without a date. Count them on the board.", 2
	})
	w.refuse(id, engineRule, 2)
	return task
}

// tripArchitect opens card t's architect case through the real trip, as
// the run does with the stop its next session's start returned.
func (w *world) tripArchitect(t kernel.Task) cases.TripOutcome {
	w.t.Helper()
	stop, due, err := w.r.ArchitectStop(w.t.Context(), t)
	if err != nil || !due {
		w.t.Fatalf("no architect's stop for %s: %v", t.ID, err)
	}
	return w.trip(cases.TripInput{TaskID: t.ID, Kind: stop.Kind, Reason: stop.Reason})
}

// awaitCase waits until case id leaves rung 1's work, which leaves it in
// status.
func (w *world) awaitCase(id int64, status string) cases.Case {
	w.t.Helper()
	await(w.t, "case to leave rung 1", func() bool { return w.caseByID(id).Status != cases.CaseOpen })
	c := w.caseByID(id)
	if c.Status != status {
		w.t.Fatalf("case %d is %s, want %s: %+v", id, c.Status, status, w.steps(id))
	}
	return c
}

func decide(args string) gwReply { return gwReply{tool: factoryd.ArchitectDecide, args: args} }

const keepAdvice = "Put the count in internal/board and call it from the console."

// A case opens once the refusals of a rule pass the corrections the
// project allows (attempts + 1), once for each card and rule, and only for
// a project with an architect whose rules name the rule.
func TestTheArchitectsCaseOpensOncePastTheCorrections(t *testing.T) {
	w := architectWorld(t)
	ctx := context.Background()
	due := func(task kernel.Task) (cases.Stop, bool) {
		t.Helper()
		s, ok, err := w.r.ArchitectStop(ctx, task)
		if err != nil {
			t.Fatal(err)
		}
		return s, ok
	}
	task := w.task("t-open", "running", func(k *kernel.Task) { k.BudgetEUR = 2 })
	w.refuse(task.ID, engineRule, 1)
	if _, ok := due(task); ok {
		t.Error("one refusal, within the one correction, opens a case")
	}
	w.refuse(task.ID, engineRule, 1)
	s, ok := due(task)
	wantReason := engineRule + " refused this card 2 times.\n\n" + engineRefusal
	if !ok || s.Kind != casekinds.CaseArchitecture || s.Reason != wantReason {
		t.Fatalf("stop = %+v, %v, want kind architecture with %q", s, ok, wantReason)
	}
	w.gw.replies = []gwReply{decide(`{"answer":"keep","advice":"` + keepAdvice + `"}`)}
	out := w.trip(cases.TripInput{TaskID: task.ID, Kind: s.Kind, Reason: s.Reason})
	if out.Rung != 1 {
		t.Fatalf("trip = %+v, want the architect at rung 1", out)
	}
	if c := w.awaitCase(out.CaseID, cases.CaseResolved); c.StateKey != engineRule {
		t.Errorf("state key %q, want the rule", c.StateKey)
	}
	w.refuse(task.ID, engineRule, 1)
	if _, ok := due(task); ok {
		t.Error("a refusal after the case opens a second case of the rule")
	}

	other := w.task("t-other", "running")
	w.refuse(other.ID, "structure/state-machine", 2)
	w.reTree(func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		p.Architect = &policy.Architect{Rules: []string{"structure/engine-*"}, File: "architecture/layers.json"}
		tree.Projects[demoProject] = p
	})
	if _, ok := due(other); ok {
		t.Error("a rule outside the globs opens a case")
	}
	w.reTree(func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		p.Architect = nil
		tree.Projects[demoProject] = p
	})
	none := w.task("t-none", "running")
	w.refuse(none.ID, engineRule, 3)
	if _, ok := due(none); ok {
		t.Error("a project without an architect opens a case")
	}
	zero := 0
	w.reTree(func(tree *policy.Tree) {
		p := tree.Projects[demoProject]
		p.Architect = &policy.Architect{Rules: []string{"structure/*"}, Attempts: &zero, File: "architecture/layers.json"}
		tree.Projects[demoProject] = p
	})
	first := w.task("t-first", "running")
	w.refuse(first.ID, engineRule, 1)
	if s, ok := due(first); !ok || s.Reason != engineRule+" refused this card 1 times.\n\n"+engineRefusal {
		t.Errorf("attempts 0, one refusal: %+v, %v", s, ok)
	}
}

// option is one option of a propose or an ask, with its action's payload.
func option(label, action, payload string) string {
	return `{"label":"` + label + `","what":"what ` + label + `","cost":"one card","risk":"little","action":"` + action + `"` + payload + `}`
}

const (
	spec20 = "Move the board reader out of the engine into internal/board, and let the console call it there, so the rule holds for every card."
	record = `"record":{"title":"The console reads through the board part","situation":"The rule refused 4 cards.","decision":"The board reader leaves the engine."}`
)

// decide's arguments are refused with a line for each part that is
// missing or past its bound.
func TestDecideNamesEachFault(t *testing.T) {
	words := func(n int) string { return strings.TrimSpace(strings.Repeat("word ", n)) }
	two := option("Keep", "keep", `,"advice":"`+keepAdvice+`"`) + "," + option("End", "close", "")
	for name, c := range map[string]struct {
		args string
		want []string
	}{
		"no answer": {`{}`, []string{"answer: empty"}},
		"keep":      {`{"answer":"keep"}`, []string{"advice: missing: tell the working agent where its code belongs so that the rule holds"}},
		"keep 151":  {`{"answer":"keep","advice":"` + words(151) + `"}`, []string{"advice: 151 words, at most 150"}},
		"keep 150":  {`{"answer":"keep","advice":"` + words(150) + `"}`, nil},
		"change": {`{"answer":"change"}`, []string{"spec: missing: write the spec of the change",
			"record: missing: give the record for the decision log with its title, situation and decision"}},
		"change whole":             {`{"answer":"change","spec":"` + spec20 + `",` + record + `}`, nil},
		"change with a short spec": {`{"answer":"change","spec":"Move the reader.",` + record + `}`, nil},
		"change with a title of no letter or digit": {`{"answer":"change","spec":"` + spec20 + `","record":{"title":"!!!","situation":"s","decision":"d"}}`,
			[]string{`record.title: "!!!" gives the record no file name: use Latin letters or digits`}},
		"propose": {`{"answer":"propose"}`, []string{
			"question: missing: give the question to the human in one sentence",
			"situation: missing: say the rule, the card and why you cannot decide alone",
			"numbers: missing: give the numbers that matter, or the text none",
			"options: 0 given, give 2 to 4",
			"recommended: missing: give the option you recommend with its reason, or the information that is missing for a recommendation"}},
		"one option": {`{"answer":"ask","question":"Should the reader move?","situation":"s","numbers":"none","options":[` + option("End", "close", "") + `],"missing":"m"}`,
			[]string{"options: 1 given, give 2 to 4"}},
		"five options": {`{"answer":"ask","question":"Should the reader move?","situation":"s","numbers":"none","options":[` +
			strings.Join([]string{option("A", "close", ""), option("B", "close", ""), option("C", "close", ""), option("D", "close", ""), option("E", "close", "")}, ",") + `],"missing":"m"}`,
			[]string{"options: 5 given, give 2 to 4"}},
		"change option without record": {`{"answer":"propose","question":"Should the reader move?","situation":"s","numbers":"none","options":[` + two + "," +
			option("Move", "change", `,"spec":"`+spec20+`"`) + `],"recommended":3,"reason":"r"}`,
			[]string{"options[2].record: missing: give the record for the decision log with its title, situation and decision"}},
		"recommended out of range": {`{"answer":"propose","question":"Should the reader move?","situation":"s","numbers":"none","options":[` + two + `],"recommended":3,"reason":"r"}`,
			[]string{"recommended: 3 names no option, give a number from 1 to 2"}},
		"neither recommended nor missing": {`{"answer":"ask","question":"Should the reader move?","situation":"s","numbers":"none","options":[` + two + `]}`,
			[]string{"recommended: missing: give the option you recommend with its reason, or the information that is missing for a recommendation"}},
		"two sentences, same labels": {`{"answer":"ask","question":"The reader moves. Should it?","situation":"s","numbers":"none","options":[` +
			option("End", "close", "") + "," + option("End", "close", "") + `],"missing":"m"}`,
			[]string{"question: more than one sentence, give one", `options[1].label: "End" is the label of an earlier option, give each option its own`}},
	} {
		if got := factoryd.ArchitectCheck([]byte(c.args), factoryd.ArchitectScope{}); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: faults\n%q\nwant\n%q", name, got, c.want)
		}
	}
}

// keep resolves the case at rung 1 with a continue whose note is the
// architect's advice, which the card's next session reads among its settled
// answers. The first request is the architect's system text, its five
// tools and the case's material, on premium under the purpose architect,
// booked to the card.
func TestKeepGivesTheNextSessionTheArchitectsAdvice(t *testing.T) {
	w := architectWorld(t)
	task := w.architectCard("t-keep")
	w.gw.replies = []gwReply{decide(`{"answer":"keep","advice":"` + keepAdvice + `"}`)}
	c := w.awaitCase(w.tripArchitect(task).CaseID, cases.CaseResolved)
	if r := c.Resolution; r == nil || r.Action != cases.ActContinue || r.By != kernel.ArchitectDecider || r.Rung != 1 ||
		!strings.Contains(r.Reason, "Advice from the architect: "+keepAdvice) {
		t.Fatalf("resolution %+v, want rung 1's continue with the advice", c.Resolution)
	}
	ofCard, err := w.pg.CasesOf(w.t.Context(), task.ID)
	if err != nil {
		t.Fatal(err)
	}
	answers, _, _ := factoryd.AnswersFrom(nil, nil, ofCard)
	if len(answers) != 1 || !strings.Contains(answers[0], "Advice from the architect: "+keepAdvice) {
		t.Errorf("the next session's answers %q lack the advice", answers)
	}
	calls := w.gw.asked()
	if len(calls) != 1 {
		t.Fatalf("%d calls, want 1", len(calls))
	}
	first := calls[0]
	wantMaterial := "Rule:\n" + engineRefusal +
		"\n\nCard:\nCount the skipped rows\n\nThe importer skips rows without a date. Count them on the board." +
		"\n\nChange:\nthe card has no pull request yet\n\nRefusals:\nthis rule refused 1 cards in 28 days\n\nDecisions:\nnone\n\nStatistics:\nnone\nCalls left 20;"
	switch {
	case first.system != architectSystem:
		t.Errorf("system text\n%s", first.system)
	case !strings.HasPrefix(first.last, wantMaterial):
		t.Errorf("material\n%s\nwant it to open\n%s", first.last, wantMaterial)
	case !reflect.DeepEqual(first.tools, []string{"read_file", "list_dir", "code_stats", "decision", "plan", "inspect", "decide"}):
		t.Errorf("tools %q", first.tools)
	case first.purpose != policy.PurposeArchitect || first.task != task.ID || first.model != policy.Premium:
		t.Errorf("call on %s for %s under %s, want premium for the card under architect", first.model, first.task, first.purpose)
	}
}

// change closes the card with the plan's name and files the plan: a plan
// card from the architect whose spec carries the record the log's next
// number takes, and the replaced card as the plan's last card, and a line
// for the inbox.
func TestChangeFilesThePlanAndClosesTheCard(t *testing.T) {
	w := architectWorld(t)
	w.decisions()
	task := w.architectCard("t-change")
	w.gw.replies = []gwReply{decide(`{"answer":"change","spec":"` + spec20 + `",` + record + `}`)}
	c := w.awaitCase(w.tripArchitect(task).CaseID, cases.CaseResolved)
	if r := c.Resolution; r == nil || r.Action != cases.ActClose || r.Reason != `Replaced by the architect's plan "Architecture: The console reads through the board part".` {
		t.Fatalf("resolution %+v", c.Resolution)
	}
	w.wantPlan(task, c, "the architect")
}

// decisions puts three records into the demo repository's decision log.
func (w *world) decisions() {
	w.fj.Commit(demoRepo, "main", "the decision log", map[string]string{
		"architecture/decisions/0001-the-layers-of-the-code.md":         "# 0001. The layers of the code\n\nDate: 2026-12-09\n",
		"architecture/decisions/0002-the-store-does-not-grow.md":        "# 0002. The store does not grow\n\nDate: 2026-12-09\n\nThe store gets no new method.\n",
		"architecture/decisions/0003-test-files-test-exported-names.md": "# 0003. Test files test exported names\n\nDate: 2026-12-09\n",
	})
}

// wantPlan finds the plan the architect's change filed for card t's case
// c, decided by by, its spec with record 0004, its inbox line and its
// start.
func (w *world) wantPlan(t kernel.Task, c cases.Case, by string) {
	w.t.Helper()
	var id, track, objective string
	if err := w.queryRow(`SELECT id, track, objective FROM tasks WHERE source = $1`, kernel.SourceArchitect).Scan(&id, &track, &objective); err != nil {
		w.t.Fatalf("the plan card: %v", err)
	}
	file := fmt.Sprintf("# 0004. The console reads through the board part\n\nDate: %s\nDecided by: %s\nCase: %d\n\n"+
		"## Situation\n\nThe rule refused 4 cards.\n\n## Decision\n\nThe board reader leaves the engine.\n\n## Rules\n\nNo rule changed.\n",
		time.Now().UTC().Format(time.DateOnly), by, c.ID)
	want := "Architecture: The console reads through the board part\n\nStructure rule this plan switches off: " + engineRule + ".\n\n" + spec20 +
		"\n\nDecision record. The first card of this plan adds the file architecture/decisions/0004-the-console-reads-through-the-board-part.md with exactly this content:\n\n```\n" +
		file + "```\n\nLast card of this plan: Count the skipped rows.\n\nThe importer skips rows without a date. Count them on the board."
	if track != policy.TrackPlan || objective != want {
		w.t.Errorf("plan card on %s:\n%s\nwant on plan:\n%s", track, objective, want)
	}
	if !slices.Contains(w.wf.started, id) {
		w.t.Errorf("the plan %s did not start", id)
	}
	var poked bool
	for _, e := range w.eventRows(kernel.EventCardFiled) {
		poked = poked || e["poke"] == "The architect started a change of the architecture: The console reads through the board part."
	}
	if !poked {
		w.t.Errorf("no inbox line among %v", w.eventRows(kernel.EventCardFiled))
	}
}

// proposal is a propose with three options, the second recommended.
func proposal() string {
	return `{"answer":"propose","question":"Should the board reader leave the engine?","situation":"The rule refused this card twice.","numbers":"4 cards in 28 days","options":[` +
		option("Keep the rule", "keep", `,"advice":"`+keepAdvice+`"`) + "," + option("Move the reader", "change", `,"spec":"`+spec20+`",`+record) + "," +
		option("End the card", "close", "") + `],"recommended":2,"reason":"The rule refused 4 cards."}`
}

// propose puts the card in Needs you with the architect's text, its
// options as the buttons, the recommended one first. A pick carries out
// its option's action with its payload: keep the advice, change the plan
// a human decided, close the card.
func TestProposeAsksAHumanWhosePickCarriesOutTheOption(t *testing.T) {
	w := architectWorld(t)
	w.decisions()
	wantText := "Should the board reader leave the engine?\n\nSituation: The rule refused this card twice.\n\nNumbers: 4 cards in 28 days\n\n" +
		"1. Keep the rule\nWhat happens: what Keep the rule\nCost: one card\nRisk: little\n\n" +
		"2. Move the reader\nWhat happens: what Move the reader\nCost: one card\nRisk: little\n\n" +
		"3. End the card\nWhat happens: what End the card\nCost: one card\nRisk: little\n\n" +
		"Recommendation: option 2, Move the reader. The rule refused 4 cards."
	var a factoryd.ArchitectAnswer
	if err := json.Unmarshal([]byte(proposal()), &a); err != nil {
		t.Fatal(err)
	}
	if got := factoryd.ArchitectText(a); got != wantText {
		t.Errorf("text\n%s\nwant\n%s", got, wantText)
	}
	picks := map[string]func(task kernel.Task, c cases.Case){
		"option_1": func(task kernel.Task, c cases.Case) {
			if r := c.Resolution; r.Action != cases.ActContinue || !strings.Contains(r.Reason, "Advice from the architect: "+keepAdvice) {
				t.Errorf("keep: %+v", r)
			}
		},
		"option_2": func(task kernel.Task, c cases.Case) {
			if r := c.Resolution; r.Action != cases.ActClose || r.Reason != `Replaced by the architect's plan "Architecture: The console reads through the board part".` {
				t.Errorf("change: %+v", r)
			}
			w.wantPlan(task, c, "a human")
		},
		"option_3": func(task kernel.Task, c cases.Case) {
			if r := c.Resolution; r.Action != cases.ActClose || r.Reason != "Closed by a human's decision in the architect's case." {
				t.Errorf("close: %+v", r)
			}
		},
	}
	for _, pick := range []string{"option_1", "option_2", "option_3"} {
		task := w.architectCard("t-" + strings.ReplaceAll(pick, "_", "-"))
		w.gw.replies = []gwReply{decide(proposal())}
		c := w.awaitCase(w.tripArchitect(task).CaseID, cases.CaseAtHuman)
		face := w.faceOf(c)
		_, details, _ := strings.Cut(wantText, "\n\n")
		story, _ := face["story"].(map[string]any)
		if face["ask"] != "Should the board reader leave the engine?" || story["Happened"] != details {
			t.Errorf("face ask %q, story %v", face["ask"], story)
		}
		var labels []string
		for _, o := range face["offers"].([]any) {
			labels = append(labels, o.(map[string]any)["label"].(string))
		}
		if want := []string{"Move the reader", "Keep the rule", "End the card"}; !reflect.DeepEqual(labels, want) {
			t.Errorf("buttons %q, want %q", labels, want)
		}
		w.act(factoryd.ActInput{TaskID: task.ID, CaseID: c.ID, By: "sebastian", Via: kernel.ViaButton, Rung: 3, Res: cases.Resolution{Action: pick}})
		picks[pick](task, w.caseByID(c.ID))
	}
}

// A conversation that gives no valid decide hands the case to the human
// with the rule and its refusal as its statement.
func TestNoDecisionGoesToTheHuman(t *testing.T) {
	w := architectWorld(t)
	task := w.architectCard("t-none")
	w.gw.replies = []gwReply{decide(`{"answer":"keep"}`), decide(`{"answer":"keep"}`)}
	c := w.awaitCase(w.tripArchitect(task).CaseID, cases.CaseAtHuman)
	face := w.faceOf(c)
	if face["ask"] != "A structure rule refused this card again, and the architect gave no decision. How should the card go on?" ||
		!strings.HasPrefix(cases.FactString(c, "reason"), engineRule+" refused this card 2 times.") {
		t.Errorf("face %v of case %+v", face, c.Facts)
	}
	if s := w.stepsOfRung(c.ID, 1); s.Actor != kernel.ArchitectDecider || !strings.HasPrefix(s.Found, "the architect's decisions were refused twice: ") {
		t.Errorf("the architect's step %+v", s)
	}
}

// The architect reads a file 200 lines at a time with their numbers, a
// folder's entries and a record of the log by its number; a path or a
// number with nothing behind it is refused by name. A read holds at most
// 24 KiB of lines: wide.go's line 2 of 30,001 bytes does not fit after line
// 1, so the first read stops there, and the second read cuts it at 24,576
// bytes on a character, which leaves "a" and 12,287 of the two-byte é.
func TestTheArchitectsTools(t *testing.T) {
	w := architectWorld(t)
	w.decisions()
	var long []string
	for i := 1; i <= 250; i++ {
		long = append(long, fmt.Sprintf("line %d", i))
	}
	w.fj.Commit(demoRepo, "main", "a long file", map[string]string{"internal/long.go": strings.Join(long, "\n") + "\n"})
	w.fj.Commit(demoRepo, "main", "a wide file", map[string]string{"internal/wide.go": "short\na" + strings.Repeat("é", 15000) + "\nafter\n"})
	task := w.architectCard("t-tools")
	call := func(tool, args string) gwReply { return gwReply{tool: tool, args: args} }
	w.gw.replies = []gwReply{
		call("read_file", `{"path":"internal/long.go"}`),
		call("read_file", `{"path":"internal/long.go","from_line":201}`),
		call("read_file", `{"path":"internal/none.go"}`),
		call("read_file", `{"path":"internal/wide.go"}`),
		call("read_file", `{"path":"internal/wide.go","from_line":2}`),
		call("list_dir", `{"path":"architecture/decisions"}`),
		call("decision", `{"number":2}`),
		call("decision", `{"number":9}`),
		decide(`{"answer":"keep","advice":"` + keepAdvice + `"}`),
	}
	w.awaitCase(w.tripArchitect(task).CaseID, cases.CaseResolved)
	calls := w.gw.asked()
	conv := calls[len(calls)-1].last
	var first, second strings.Builder
	first.WriteString("internal/long.go on main, lines 1 to 200 of 250:\n")
	for i := 1; i <= 200; i++ {
		fmt.Fprintf(&first, "%d\tline %d\n", i, i)
	}
	first.WriteString("more: call read_file with from_line 201\n")
	second.WriteString("internal/long.go on main, lines 201 to 250 of 250:\n")
	for i := 201; i <= 250; i++ {
		fmt.Fprintf(&second, "%d\tline %d\n", i, i)
	}
	for _, want := range []string{
		"tool read_file {\"path\":\"internal/long.go\"} answered:\n" + first.String(),
		"tool read_file {\"from_line\":201,\"path\":\"internal/long.go\"} answered:\n" + second.String(),
		"tool read_file {\"path\":\"internal/none.go\"} answered:\ntool error: no file internal/none.go on main: list its folder with list_dir\n",
		"tool read_file {\"path\":\"internal/wide.go\"} answered:\ninternal/wide.go on main, lines 1 to 1 of 3:\n1\tshort\nmore: call read_file with from_line 2\n\n(calls left",
		"tool read_file {\"from_line\":2,\"path\":\"internal/wide.go\"} answered:\ninternal/wide.go on main, lines 2 to 2 of 3:\n2\ta" + strings.Repeat("é", 12287) +
			"…\nline 2 is cut at 24576 bytes\nmore: call read_file with from_line 3\n\n(output cut)",
		"tool list_dir {\"path\":\"architecture/decisions\"} answered:\narchitecture/decisions on main, 3 entries:\narchitecture/decisions/0001-the-layers-of-the-code.md\n" +
			"architecture/decisions/0002-the-store-does-not-grow.md\narchitecture/decisions/0003-test-files-test-exported-names.md\n",
		"tool decision {\"number\":2} answered:\n# 0002. The store does not grow\n\nDate: 2026-12-09\n\nThe store gets no new method.\n",
		"tool decision {\"number\":9} answered:\ntool error: no record 0009 in architecture/decisions on main\n",
	} {
		if !strings.Contains(conv, want) {
			t.Errorf("the conversation lacks\n%s\nin\n%s", want, conv)
		}
	}
	if !strings.Contains(calls[0].last, "Decisions:\n0001 The layers of the code\n0002 The store does not grow\n0003 Test files test exported names\n") {
		t.Errorf("the first request's decision log:\n%s", calls[0].last)
	}
}

// The architect inspects the project through its gate: its call runs one pod
// beside demo-app's gate, under the project's label, the conversation reads
// the exit line over the log, and the pod is deleted.
func TestTheArchitectInspectsThroughTheGate(t *testing.T) {
	w := architectWorld(t)
	w.decisions()
	task := w.architectCard("t-inspect")
	ended := make(chan string, 1)
	go func() {
		paths := w.api.AwaitPods("factory-agents-gate-demo-app", "inspect-", 1)
		if len(paths) != 1 {
			w.t.Error("no inspection pod beside demo-app's gate")
			ended <- ""
			return
		}
		pod, _ := w.api.Object(paths[0])
		if !reflect.DeepEqual(pod["metadata"].(map[string]any)["labels"], map[string]any{"factory/inspect": demoProject}) {
			w.t.Errorf("the pod's labels %v, want the project's alone", pod["metadata"].(map[string]any)["labels"])
		}
		w.api.SetLog(paths[0], "NAME AGE\nweb-1 3d\n")
		w.api.EndPod(paths[0], "Succeeded", "", 0)
		ended <- paths[0]
	}()
	w.gw.replies = []gwReply{
		{tool: "inspect", args: `{"command":"kubectl get pods -n demo-staging"}`},
		decide(`{"answer":"keep","advice":"` + keepAdvice + `"}`),
	}
	w.awaitCase(w.tripArchitect(task).CaseID, cases.CaseResolved)
	if path := <-ended; path == "" {
		t.Fatal("no pod ran the command")
	} else if _, exists := w.api.Object(path); exists {
		t.Errorf("the inspection pod %s was not deleted", path)
	}
	calls := w.gw.asked()
	if conv := calls[len(calls)-1].last; !strings.Contains(conv, "tool inspect {\"command\":\"kubectl get pods -n demo-staging\"} answered:\nexit 0, 18 bytes\nNAME AGE\nweb-1 3d\n") {
		t.Errorf("the conversation lacks the inspection's answer:\n%s", conv)
	}
}
