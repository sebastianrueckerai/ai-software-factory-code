package planning_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// questRenamed is p with criterion links_crud filed as links_crud_v2.
func questRenamed(p factoryd.Plan, replaces string) factoryd.Plan {
	p.Criteria = slices.Clone(p.Criteria)
	p.Cards = slices.Clone(p.Cards)
	p.Cards[1].Acceptance = slices.Clone(p.Cards[1].Acceptance)
	p.Cards[3].Acceptance = slices.Clone(p.Cards[3].Acceptance)
	p.Criteria[0].ID, p.Criteria[0].Replaces = "links_crud_v2", replaces
	p.Cards[1].Acceptance[0].Criterion = "links_crud_v2"
	p.Cards[3].Acceptance[1].Criterion = "links_crud_v2"
	return p
}

func TestFilePartRefusesABrokenAmendmentAndTakesTheSameBytesAgain(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questTask(w)
	if res, err := questFile(w, questPlan()); err != nil || res.Revision != 1 {
		t.Fatalf("revision 1: %+v (%v)", res, err)
	}
	changed := questPlan()
	changed.Criteria[0].Expected = "201 and the audit row"
	for name, tc := range map[string]struct {
		p    factoryd.Plan
		want string
	}{
		"replaces an id the previous revision does not hold": {questRenamed(questPlan(), "gone"), "criterion links_crud_v2: replaces gone, an id the previous revision does not hold"},
		"the same id with another definition":                {changed, "criterion links_crud: revision 1 holds this id with another definition; a changed criterion files under a new id"},
	} {
		res, err := questFile(w, tc.p)
		if err != nil || !slices.Equal(res.Findings, []string{tc.want}) {
			t.Fatalf("%s: findings %q (%v), want [%q]", name, res.Findings, err, tc.want)
		}
		if rev, _, _ := w.pg.PlanRevision(ctx, "t-plan", 0); rev.Revision != 1 {
			t.Fatalf("%s: a refused amendment landed as revision %d", name, rev.Revision)
		}
	}
	res, err := questFile(w, questPlan())
	if err != nil || res.Revision != 1 || len(res.Findings) != 0 {
		t.Fatalf("re-filed the same plan: %+v (%v)", res, err)
	}
	if catches, _ := w.pg.PlanCatches(ctx, "t-plan"); len(catches) != 0 {
		t.Fatalf("the re-file wrote records: %+v", catches)
	}
}

// questStarted marks card key started against revision 1, as its first
// session would.
func questStarted(w *world, key string) kernel.Task {
	w.t.Helper()
	c := w.cardsByKey()[key]
	questSetCard(w, c.ID, "running", 1)
	return w.cardsByKey()[key]
}

// questRefusedStartedChange files p, which changes the entry of the started
// card redirects: the one finding names it, and no new revision is stored.
func questRefusedStartedChange(w *world, p factoryd.Plan, newest int) {
	w.t.Helper()
	res, err := questFile(w, p)
	want := []string{"card redirects started against revision 1: keep its entry as revision 1 has it, or leave its key out to stop it"}
	if err != nil || !slices.Equal(res.Findings, want) {
		w.t.Fatalf("a started card's entry changed: %+v, %v, want the findings %q", res, err, want)
	}
	if rev, _, _ := w.pg.PlanRevision(context.Background(), "t-plan", 0); rev.Revision != newest {
		w.t.Fatalf("a refused amendment landed as revision %d", rev.Revision)
	}
}

// questStats is a fifth card of the plan, so a rebrief counts "of 5".
func questStats(p factoryd.Plan) factoryd.Plan {
	p.Cards = slices.Insert(slices.Clone(p.Cards), 3, factoryd.PlanCard{Key: "stats", Role: factoryd.RoleFeature, Title: "Click stats", Why: "So the plan's feature gets built.",
		Summary: "It builds the card's part of the plan. Its acceptance tests check it.", Brief: "GET /api/links/<slug>/stats answers the clicks.",
		Directories: []string{"internal/stats"}, Acceptance: []factoryd.PlanItem{{Criterion: "links_crud", Text: "TestStats in internal/stats answers 200"}}})
	return p
}

func TestRequestPlanAmendmentMovesAnUnstartedCardsImageAndKeepsAStartedOne(t *testing.T) {
	w := newWorld(t)
	questPins(w, map[string]policy.ImagePin{"browser": {Digest: "sha256:" + strings.Repeat("b", 64), Key: "k-927695707916775c36d611ff", Tools: []string{"chromium"}}})
	if ref := questFiled(w, questPlan()); len(ref.Filed) != 4 {
		t.Fatalf("the children: %+v", ref)
	}
	started := questStarted(w, "redirects")
	amend := questStats(questPlan())
	amend.Cards[1].Image = "browser"
	if res := questAmend(w, amend); len(res.Findings) != 0 || res.Revision != 2 {
		t.Fatalf("the amendment: %+v", res)
	}
	cards := w.cardsByKey()
	if got := cards["links-api"].Image; got != "browser" {
		t.Errorf("the never-started card's image %q, want browser", got)
	}
	if got := cards["redirects"].Image; got != "" {
		t.Errorf("the started card's image %q, want its own", got)
	}
	if got := cards["redirects"].Objective; got != started.Objective {
		t.Errorf("the started card was rebriefed:\n%s\nwant:\n%s", got, started.Objective)
	}
	amend.Cards[2].Image = "browser"
	questRefusedStartedChange(w, amend, 2)
}

func TestFilePartRefileOfTheNewestRevisionIsANoopEvenWhenItsHashDrifted(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questTask(w)
	amend := questRenamed(questPlan(), "links_crud")
	if res, err := questFile(w, questPlan()); err != nil || res.Revision != 1 {
		t.Fatalf("revision 1: %+v (%v)", res, err)
	}
	if res, err := questFile(w, amend); err != nil || len(res.Findings) != 0 || res.Revision != 2 {
		t.Fatalf("the amendment: %+v (%v)", res, err)
	}
	before, _ := w.pg.PlanCatches(ctx, "t-plan")
	res, err := questFile(w, amend)
	if err != nil || len(res.Findings) != 0 || res.Revision != 2 {
		t.Fatalf("the re-file: %+v (%v)", res, err)
	}
	if rev, _, _ := w.pg.PlanRevision(ctx, "t-plan", 0); rev.Revision != 2 {
		t.Fatalf("the re-file landed as revision %d", rev.Revision)
	}
	if catches, _ := w.pg.PlanCatches(ctx, "t-plan"); len(catches) != len(before) {
		t.Fatalf("the re-file wrote records: %+v", catches)
	}
	if evs, _ := w.pg.TaskEventsOfKind(ctx, "t-plan", factoryd.EventPlanRevision, 10); len(evs) != 2 {
		t.Fatalf("plan_revision rows %d, want one per filed revision", len(evs))
	}

	if _, err := w.pg.DB().ExecContext(ctx, `UPDATE plan_revisions SET sha256 = 'drifted' WHERE task_id = 't-plan' AND revision = 2`); err != nil {
		t.Fatal(err)
	}
	if res, err := questFile(w, amend); err != nil || len(res.Findings) != 0 || res.Revision != 2 {
		t.Fatalf("the re-file after the hash drifted: %+v (%v)", res, err)
	}
	if rev, _, _ := w.pg.PlanRevision(ctx, "t-plan", 0); rev.Revision != 2 {
		t.Fatalf("the drifted re-file landed as revision %d", rev.Revision)
	}
}

// questAmendment is the plan with links_crud filed again as links_crud_v2,
// redirect_302 and its card gone, the foundation rebriefed and links-api
// carried on by links-api-2 from its work.
func questAmendment() factoryd.Plan {
	p := questPlan()
	p.Criteria = slices.Clone(p.Criteria)
	p.Cards = slices.Clone(p.Cards)
	p.Cards[0].Brief = "Foundation: layout, contract, schema, migrations."
	p.Cards[1].Key, p.Cards[1].From = "links-api-2", "links-api"
	p.Cards[1].Acceptance = slices.Clone(p.Cards[1].Acceptance)
	p.Cards[1].Acceptance[0].Criterion = "links_crud_v2"
	p.Cards[3].Acceptance = slices.Clone(p.Cards[3].Acceptance[:2])
	p.Cards[3].Acceptance[1].Criterion = "links_crud_v2"
	p.Cards = append(p.Cards[:2], p.Cards[3:]...)
	p.Criteria[0].ID, p.Criteria[0].Replaces, p.Criteria[0].Expected = "links_crud_v2", "links_crud", "201 and the audit row"
	p.Criteria = append(p.Criteria[:1], p.Criteria[2:]...)
	return p
}

func TestFilePartAmendmentRecordsTheCriteriasFateRestartsAndContinuesTheBranch(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	if ref := questFiled(w, questPlan()); len(ref.Filed) != 4 {
		t.Fatalf("the children: %+v", ref)
	}
	started := w.cardsByKey()["links-api"]
	questSetCard(w, started.ID, "running", 1)
	if _, err := w.pg.DB().ExecContext(ctx, `UPDATE tasks SET sha = 'b0' WHERE id = $1`, started.ID); err != nil {
		t.Fatal(err)
	}
	final := w.cardsByKey()["integration"]
	if _, err := w.pg.DB().ExecContext(ctx, `UPDATE tasks SET status = 'done', finished_at = now() WHERE id = $1`, final.ID); err != nil {
		t.Fatal(err)
	}
	w.f.AddRepo(questFork, map[string]string{"README.md": "hi\n"})
	head := w.f.Commit(questFork, "factory/"+started.ID, "the links work", map[string]string{"link.go": "package links\n"})
	oldStarted, oldFinal := started.Objective, final.Objective

	if res := questAmend(w, questAmendment()); len(res.Findings) != 0 || res.Revision != 2 {
		t.Fatalf("the amendment: %+v", res)
	}
	rev, _, _ := w.pg.PlanRevision(ctx, "t-plan", 2)
	var stored factoryd.Plan
	if err := json.Unmarshal(rev.Plan, &stored); err != nil || len(stored.Cards) != 3 || stored.Cards[1].Key != "links-api-2" || stored.Cards[1].From != "links-api" {
		t.Fatalf("revision 2 = %s, %v: want links-api-2 from links-api in links-api's place", rev.Plan, err)
	}
	catches, _ := w.pg.PlanCatches(ctx, "t-plan")
	var got []string
	for _, c := range catches {
		got = append(got, fmt.Sprintf("%d %s %s %s", c.Revision, c.Kind, c.Finder, c.Detail))
	}
	if !slices.Equal(got, []string{"2 criterion planner links_crud_v2 replaces links_crud", "2 criterion planner redirect_302 removed"}) {
		t.Fatalf("the records %q", got)
	}

	cards := w.cardsByKey()
	if c := cards["foundation"]; c.Status != "queued" || !strings.Contains(c.Objective, "Foundation: layout, contract, schema, migrations.") {
		t.Fatalf("the never-started card kept its old brief:\n%s", c.Objective)
	}
	if c := cards["links-api"]; c.Status != "closed" || c.Objective != oldStarted || c.PlanRevision != 1 {
		t.Fatalf("the started card the revision drops is %s, revision %d, want closed with its brief\n%s", c.Status, c.PlanRevision, c.Objective)
	}
	var closeReason string
	for _, c := range w.f.Issue("linkshort/linkshort", started.IssueNumber).Comments {
		if strings.Contains(c.Body, "closed: the plan's revision 2 drops it") {
			closeReason = c.Body
		}
	}
	if closeReason == "" {
		t.Fatalf("the stopped card's issue #%d carries no close reason", started.IssueNumber)
	}
	if c := cards["integration"]; c.Status != "done" || c.Objective != oldFinal {
		t.Fatalf("the final card was touched:\n%s", c.Objective)
	}
	dropped := cards["redirects"]
	if dropped.Status != "closed" || w.f.Issue("linkshort/linkshort", dropped.IssueNumber).State != "closed" {
		t.Fatalf("the dropped card is %s, its issue %q; want both closed", dropped.Status, w.f.Issue("linkshort/linkshort", dropped.IssueNumber).State)
	}
	var dropReason string
	for _, c := range w.f.Issue("linkshort/linkshort", dropped.IssueNumber).Comments {
		if strings.Contains(c.Body, "the plan's revision 2 drops the card redirects") {
			dropReason = c.Body
		}
	}
	if dropReason == "" {
		t.Fatalf("the dropped card's issue carries no close reason")
	}

	// the spec changed with the amendment, so revision 2 asks its own
	// confirmation; a human's confirm files its cards
	if ref := questRequestRevision(w, 2); len(ref.Filed) != 0 {
		t.Fatalf("revision 2 filed before its confirmation: %+v", ref)
	}
	qs, err := w.pg.PlanQuestions(ctx, "t-plan", 2)
	if err != nil || len(qs) == 0 {
		t.Fatalf("revision 2's questions %+v (%v)", qs, err)
	}
	if err := w.pg.AnswerPlanQuestion(ctx, "t-plan", 2, len(qs), factoryd.DecisionConfirm, "", "alice"); err != nil {
		t.Fatal(err)
	}
	if ref := questRequestRevision(w, 2); len(ref.Refused) != 0 || len(ref.Filed) != 3 {
		t.Fatalf("filing revision 2: %+v", ref)
	}
	next := w.cardsByKey()["links-api-2"]
	if next.SHA != "b0" || questBranchOf(t, w, next.ID) != head {
		t.Fatalf("links-api-2 filed at %q, its branch at %q; want links-api's base b0 and its head %s", next.SHA, questBranchOf(t, w, next.ID), head)
	}
}

// questDeps are the task ids card key's row waits on.
func questDeps(w *world, key string) []string {
	w.t.Helper()
	rows, err := w.pg.DB().Query(`SELECT depends_on FROM task_deps d JOIN tasks t ON t.id = d.task_id
		WHERE t.parent_task = 't-plan' AND t.plan_key = $1 ORDER BY depends_on`, key)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var dep string
		if err := rows.Scan(&dep); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, dep)
	}
	return out
}

// questFinal is the reason of card id's final timeline step, "" for none.
func questFinal(t *testing.T, w *world, id string) string {
	t.Helper()
	b, err := w.objects.Get(context.Background(), "sessions/"+id+"/timeline.jsonl")
	if err != nil {
		return ""
	}
	var reason string
	for line := range strings.SplitSeq(strings.TrimSpace(string(b)), "\n") {
		var m struct {
			Step   string `json:"step"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal([]byte(line), &m) == nil && m.Step == "final" {
			reason = m.Reason
		}
	}
	return reason
}

// questDropStarted is questAmendment without dropping redirect_302 or its
// card: it drops only the started links-api key, carried on by links-api-2.
func questDropStarted() factoryd.Plan {
	p := questAmendment()
	red := questPlan().Cards[2]
	red.DependsOn = nil
	p.Cards = append(slices.Clone(p.Cards[:2]), red, p.Cards[2])
	p.Criteria = append(slices.Clone(p.Criteria), factoryd.PlanCriterion{ID: "redirect_302", Kind: factoryd.CriterionTest, Promise: "A short link sends its visitor on.",
		Claim: "a slug redirects", Inputs: "GET /abc", Expected: "302", Suite: "internal/links", Name: "TestRedirect"})
	integration := questPlan().Cards[3]
	p.Cards[3].Acceptance = append(slices.Clone(p.Cards[3].Acceptance), integration.Acceptance[2])
	return p
}

func TestRequestPlanStopsADroppedStartedCardForTheReplan(t *testing.T) {
	w := newWorld(t)
	if ref := questFiled(w, questPlan()); len(ref.Filed) != 4 {
		t.Fatalf("the children: %+v", ref)
	}
	started := w.cardsByKey()["links-api"]
	questSetCard(w, started.ID, "running", 1)
	cards := w.cardsByKey()
	questAmend(w, questDropStarted())

	if c := w.cardsByKey()["links-api"]; c.Status != "closed" {
		t.Fatalf("the dropped started card is %s, want closed", c.Status)
	}
	if got := questDeps(w, "redirects"); !slices.Equal(got, []string{cards["foundation"].ID, "t-plan"}) {
		t.Fatalf("redirects waits on %v, want the foundation and the plan", got)
	}
	if reason := questFinal(t, w, started.ID); reason != "the plan's revision 2 drops it" {
		t.Fatalf("final reason %q, want the plan's revision 2 drops it", reason)
	}
	if is := w.f.Issue("linkshort/linkshort", started.IssueNumber); is.State != "closed" {
		t.Fatalf("the stopped card's issue is %q, want closed", is.State)
	}
}

func TestFilePartRecordsTheRevisionRowOnceAndANewValueUnderAHeldShaIsNoRevision(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questTask(w)
	questRun(w)
	first := questPlan()
	if res, err := questFile(w, first); err != nil || res.Revision != 1 {
		t.Fatalf("revision 1: %+v (%v)", res, err)
	}
	again := func() factoryd.Plan { p := questPlan(); p.Summary = "The pages read well, again."; return p }
	questAmend(w, again())
	if res, err := questFile(w, again()); err != nil || res.Revision != 2 || len(res.Findings) != 0 {
		t.Fatalf("filing revision 2 again: %+v (%v)", res, err)
	}
	evs, _ := w.pg.TaskEventsOfKind(ctx, "t-plan", factoryd.EventPlanRevision, 10)
	if len(evs) != 2 {
		t.Fatalf("plan_revision rows = %d, want one per revision", len(evs))
	}

	// a plan that differs by value but hashes to the stored sha is no new
	// revision: the store returns the one it holds
	if _, err := w.pg.DB().ExecContext(ctx, `UPDATE plan_revisions SET sha256 = 'sha-2-again' WHERE task_id = 't-plan' AND revision = 2`); err != nil {
		t.Fatal(err)
	}
	if n, err := w.pg.AddPlanRevision(ctx, "t-plan", json.RawMessage(`{"summary":"by value another plan"}`), "sha-2-again"); err != nil || n != 2 {
		t.Fatalf("AddPlanRevision under a held sha = %d (%v), want revision 2", n, err)
	}
	if evs, _ = w.pg.TaskEventsOfKind(ctx, "t-plan", factoryd.EventPlanRevision, 10); len(evs) != 2 {
		t.Fatalf("plan_revision rows = %d after the held sha, want none new", len(evs))
	}
	if rev, _, _ := w.pg.PlanRevision(ctx, "t-plan", 2); !strings.Contains(string(rev.Plan), "read well, again") {
		t.Fatalf("the held revision was overwritten: %s", rev.Plan)
	}
}

func TestRequestPlanRecordsTheCutsFactsOnceAndClosesTheGroupAtThePlansClose(t *testing.T) {
	ctx := context.Background()
	w := newWorld(t)
	questTask(w)
	tl := &factoryd.Timeline{Objects: w.objects, Events: w.pg, Store: w.pg}
	if res, err := questFile(w, questPlan()); err != nil || res.Revision != 1 {
		t.Fatalf("revision 1: %+v (%v)", res, err)
	}
	questConfirmFirst(w)
	old := w.cardsByKey()["links-api"]
	if _, err := w.pg.DB().ExecContext(ctx, `UPDATE tasks SET status = 'closed', finished_at = now(), plan_revision = 2, spent_eur = 4.2,
		attempts = 3 WHERE id = $1`, old.ID); err != nil {
		t.Fatal(err)
	}
	if err := tl.Append(ctx, "t-plan", "replan", map[string]any{"origin": factoryd.ReplanCut, "card": old.ID, "work": "the links",
		"stops": []string{old.ID}, "revision": 2, "session": 3, "spent": 4.2}); err != nil {
		t.Fatal(err)
	}
	if res := questAmend(w, questAmendment()); len(res.Findings) != 0 || res.Revision != 2 {
		t.Fatalf("the cut's filing: %+v", res)
	}
	questConfirmFile(w, 2)

	rows := func() []kernel.Event {
		ev, err := w.pg.TaskEventsOfKind(ctx, old.ID, factoryd.EventCut, 10)
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}
	if got := rows(); len(got) != 1 {
		t.Fatalf("cut rows %+v, want one however often the filing runs", got)
	}
	row := rows()[0]
	next := w.cardsByKey()["links-api-2"]
	into, ok := row.Detail["into"].([]any)
	if row.TaskID != old.ID || row.IssueNumber != old.IssueNumber || !ok || len(into) != 1 ||
		fmt.Sprint(into[0]) != fmt.Sprint(next.IssueNumber) || row.Detail["plan"] != "t-plan" || row.Detail["group"] != "t-plan" ||
		row.Detail["revision"] != float64(2) || row.Detail["session"] != float64(3) || row.Detail["spent"] != 4.2 {
		t.Fatalf("the cut's row %+v, want it on #%d into the new card at revision 2 of group t-plan", row, old.IssueNumber)
	}
	if _, closed, err := w.pg.PlanClosed(ctx, "t-plan"); err != nil || closed {
		t.Fatalf("the cut's group reads closed before its close: %t (%v)", closed, err)
	}
	(&factoryd.Timeline{Objects: w.objects, Events: w.pg, Store: w.pg}).RecordRow(ctx, "t-plan", factoryd.EventPlanClosed, factoryd.FactoryDecider, factoryd.ViaFactoryd, map[string]any{"criteria": 2})
	closedAt, closed, err := w.pg.PlanClosed(ctx, "t-plan")
	if err != nil || !closed || closedAt.IsZero() {
		t.Fatalf("the closed group: %t at %v (%v)", closed, closedAt, err)
	}
}
