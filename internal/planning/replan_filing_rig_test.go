package planning_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// replanCard is a feature card of key and brief that works under key/ and proves the invariant.
func replanCard(key, role, brief string) answers.Card {
	return answers.Card{Key: key, Role: role, Title: key, Why: "so " + key + " works", Summary: "It builds " + key + ". A test shows it.", Brief: brief,
		Directories: []string{key + "/"}, Acceptance: []answers.Item{{Criterion: "all_green", Text: "go test ./... passes"}}}
}

// replanFrom is a card that goes on from the old card from.
func replanFrom(key, from string) answers.Card {
	c := replanCard(key, "feature", "goes on from "+from)
	c.From = from
	return c
}

// replanAnswer is the plan a replan files: cards under one invariant.
func replanAnswer(cards ...answers.Card) answers.ReplanAnswer {
	return answers.ReplanAnswer{
		Spec:     answers.SpecBody{Outcome: "A link shortener: links with slugs that redirect."},
		Summary:  "The record's plan.",
		Criteria: []answers.Criterion{{ID: "all_green", Kind: "invariant", Promise: "The existing tests stay green.", Suite: "./..."}},
		Cards:    cards,
	}
}

// replanRecord is the plan's record at revision 2: api merged, ui started open at revision 1, docs never started
// (revision 2 rebriefed it), cli closed and int the integration card merged.
func replanRecord(docs string) answers.ReplanAnswer {
	return replanAnswer(replanCard("api", "feature", "the api"), replanCard("ui", "feature", "the ui"), replanCard("docs", "feature", docs),
		replanCard("cli", "feature", "the cli"), replanCard("int", "integration", "the whole"))
}

// replanFiling is plan p (issue 1, running) with its record of five cards and revisions 1 and 2 stored and a person's replan pending.
type replanFiling struct {
	*replanFx
	record answers.ReplanAnswer
}

func replanFilingWorld(t *testing.T) *replanFiling {
	t.Helper()
	return replanFilingWorldRev1(t, replanRecord("the docs"))
}

// replanFilingWorldRev1 is a filing world whose first revision is rev1, for the cases that judge
// what the started cards' revision held.
func replanFilingWorldRev1(t *testing.T, rev1 answers.ReplanAnswer) *replanFiling {
	t.Helper()
	x := replanBase(t)
	x.world.create(kernel.Task{ID: "p", Kind: "agent", Status: "running", Track: policy.TrackPlan, Process: "spec", Repository: repo, SHA: "abc123",
		IssueNumber: 1, Author: "alice", AuthorWriter: true, RequiredCapabilities: []string{"planner"}, BudgetEUR: 5, Objective: "Link shortener"})
	x.putTimeline("p", nil)
	x.shape(false, true)
	f := &replanFiling{replanFx: x, record: replanRecord("the docs, rebriefed")}
	f.revision(rev1)
	f.revision(f.record)
	for _, c := range []struct {
		id, key, status string
		issue           int64
		merge           string
		rev             int
	}{
		{"t-api", "api", "done", 2, "m-api", 1},
		{"t-ui", "ui", "running", 3, "", 1},
		{"t-docs", "docs", "queued", 4, "", 0},
		{"t-cli", "cli", "closed", 5, "", 1},
		{"t-int", "int", "done", 6, "m-int", 2},
	} {
		x.card(c.id, c.key, c.issue, c.status, c.rev)
		x.exec(`UPDATE tasks SET merge_commit = $2 WHERE id = $1`, c.id, c.merge)
	}
	if err := x.pg.AddTaskDeps(context.Background(), "t-ui", []string{"t-api"}); err != nil {
		x.t.Fatal(err)
	}
	x.append("p", "replan", map[string]any{"origin": factoryd.ReplanPerson, "by": "ana", "comment": "change it", "revision": 2})
	return f
}

// revision stores plan as p's next revision.
func (f *replanFiling) revision(plan answers.ReplanAnswer) {
	f.t.Helper()
	raw, err := json.Marshal(plan)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.pg.AddPlanRevision(context.Background(), "p", raw, time.Now().String()); err != nil {
		f.t.Fatal(err)
	}
}

// file files plan as the replan step's part, the answer of the planner's session.
func (f *replanFiling) file(plan answers.ReplanAnswer) factoryd.PlanResult {
	f.t.Helper()
	raw, err := json.Marshal(plan)
	if err != nil {
		f.t.Fatal(err)
	}
	res, err := f.runner.FilePart(context.Background(), "p", "planner-replan", raw)
	if err != nil {
		f.t.Fatalf("FilePart: %v", err)
	}
	return res
}

// clean is a revision that keeps api and ui verbatim, drops docs, changes cli into cli2 and adds the new integration card int2.
func (f *replanFiling) clean() answers.ReplanAnswer {
	c := f.record.Cards
	return replanAnswer(c[0], c[1], replanFrom("cli2", "cli"), replanCard("int2", "integration", "the whole again"))
}

// replanShape rebuilds the runner under the fixture policy with the process's plan shape set to foundation and integration.
func (x *replanFx) shape(foundation, integration bool) {
	x.t.Helper()
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		x.t.Fatal(err)
	}
	spec := string(files["processes/spec.yaml"])
	spec = strings.Replace(spec, "foundation: true", fmt.Sprintf("foundation: %t", foundation), 1)
	spec = strings.Replace(spec, "integration: true", fmt.Sprintf("integration: %t", integration), 1)
	files["processes/spec.yaml"] = []byte(spec)
	tree, err := policy.ParseTree(files)
	if err != nil {
		x.t.Fatal(err)
	}
	v, _, err := x.pg.RecordPolicy(context.Background(), "replan", tree)
	if err != nil {
		x.t.Fatal(err)
	}
	x.cfg.Policy = func() policy.Version { return v }
	x.cfg.PolicyVersion = func(context.Context, int64) (policy.Version, bool, error) { return v, true, nil }
	x.withCompletion()
}

// cut gives the plan a pending cut of card id whose work sits on the fork's branch (work), and
// makes the fork hold that branch when it does.
func (f *replanFiling) cut(id string, work bool) {
	f.t.Helper()
	if work {
		f.world.f.AddRepo("factory-agent/linkshort", map[string]string{"README.md": "hi\n"})
		f.world.f.Commit("factory-agent/linkshort", "factory/"+id, "the cut card's work", map[string]string{"go.mod": "module x\n"})
	}
	detail := map[string]any{"origin": factoryd.ReplanCut, "card": id, "work": "the half", "stops": []string{id}, "revision": 2}
	f.append("p", "replan", detail)
}

// cutOffMain gives the plan a pending person's replan that takes work off main first.
func (f *replanFiling) cutOffMain() {
	f.t.Helper()
	f.append("p", "replan", map[string]any{"origin": factoryd.ReplanPerson, "by": "ana", "comment": "change it", "revision": 2, "off_main": true})
}

// revert files the cards a replan takes off main, the answer of the planner's revert step, and
// fails the test unless the door takes them.
func (f *replanFiling) revert(keys ...string) {
	f.t.Helper()
	if got := f.tryRevert(keys); len(got) != 0 {
		f.t.Fatalf("the revert part: %q", got)
	}
}

// tryRevert files the revert part and answers the door's findings.
func (f *replanFiling) tryRevert(keys []string) []string {
	f.t.Helper()
	a := answers.RevertAnswer{}
	for _, k := range keys {
		a.Cards = append(a.Cards, answers.Revert{Key: k, Reason: "it breaks the links"})
	}
	raw, err := json.Marshal(a)
	if err != nil {
		f.t.Fatal(err)
	}
	res, err := f.runner.FilePart(context.Background(), "p", "planner-revert", raw)
	if err != nil {
		f.t.Fatalf("the revert part: %v", err)
	}
	return res.Findings
}

// reverted marks old card id taken off main.
func (f *replanFiling) reverted(id string) {
	f.t.Helper()
	if _, err := f.pg.MarkReverted(context.Background(), id, time.Now()); err != nil {
		f.t.Fatal(err)
	}
}

// appendRecordCard adds card to the plan's newest stored revision, whose record the findings read
// as the revision before.
func (f *replanFiling) appendRecordCard(card answers.Card) {
	f.t.Helper()
	rev, ok, err := f.pg.PlanRevision(context.Background(), "p", 0)
	if err != nil || !ok {
		f.t.Fatalf("PlanRevision: %v, %v", ok, err)
	}
	var r answers.ReplanAnswer
	if err := json.Unmarshal(rev.Plan, &r); err != nil {
		f.t.Fatal(err)
	}
	r.Cards = append(r.Cards, card)
	raw, err := json.Marshal(r)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.pg.AddPlanRevision(context.Background(), "p", raw, time.Now().String()); err != nil {
		f.t.Fatal(err)
	}
}

// appendRecordCriterion adds criterion to the plan's newest stored revision.
func (f *replanFiling) appendRecordCriterion(criterion answers.Criterion) {
	f.t.Helper()
	rev, ok, err := f.pg.PlanRevision(context.Background(), "p", 0)
	if err != nil || !ok {
		f.t.Fatalf("PlanRevision: %v, %v", ok, err)
	}
	var r answers.ReplanAnswer
	if err := json.Unmarshal(rev.Plan, &r); err != nil {
		f.t.Fatal(err)
	}
	r.Criteria = append(r.Criteria, criterion)
	raw, err := json.Marshal(r)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.pg.AddPlanRevision(context.Background(), "p", raw, time.Now().String()); err != nil {
		f.t.Fatal(err)
	}
}

// refiled files a clean revision, whose cards become the record's, and stores its two new cards as
// tasks: cli2 and int2 are cards of the record then, so a second clean revision keeps cli2's from.
func (f *replanFiling) refiled() {
	f.t.Helper()
	if res := f.file(f.clean()); len(res.Findings) != 0 {
		f.t.Fatalf("the first clean filing: %q", res.Findings)
	}
	f.card("t-cli2", "cli2", 7, "queued", 0)
	f.card("t-int2", "int2", 8, "queued", 0)
}

// cutSuccessor fails t-ui into its successor (issue 10), which carries its key, went on from its
// branch and was cut: the record holds it last, as the old cards read it.
func (f *replanFiling) cutSuccessor(work bool) {
	f.t.Helper()
	f.exec(`UPDATE tasks SET status = 'failed', finished_at = now() WHERE id = 't-ui'`)
	succ := factoryd.SuccessorID("t-ui")
	if err := f.pg.CreateSuccessor(context.Background(), "t-ui", kernel.Task{ID: succ, Kind: "agent", Track: policy.TrackDirect,
		Source: factoryd.SourceSuccessor, Parent: "p", PlanKey: "ui", PlanRevision: 1, Repository: repo, IssueNumber: 10, Status: "closed"}); err != nil {
		f.t.Fatal(err)
	}
	f.exec(`UPDATE tasks SET finished_at = now() WHERE id = $1`, succ)
	if work {
		if f.world.f.Repo("factory-agent/linkshort") == nil {
			f.world.f.AddRepo("factory-agent/linkshort", map[string]string{"README.md": "hi\n"})
		}
		f.world.f.Commit("factory-agent/linkshort", "factory/"+succ, "the successor's work", map[string]string{"go.mod": "module x\n"})
	}
	f.append("p", "replan", map[string]any{"origin": factoryd.ReplanCut, "card": succ, "work": "the half", "stops": []string{succ}, "revision": 2})
}

// withoutPendingReplan rewrites the plan's timeline without its pending replan step, for the
// worlds whose pending replan is a cut the test appends itself.
func (f *replanFiling) withoutPendingReplan() {
	f.t.Helper()
	raw, err := f.objects.Get(context.Background(), "sessions/p/timeline.jsonl")
	if err != nil {
		f.t.Fatal(err)
	}
	var kept [][]byte
	for _, l := range bytes.Split(bytes.TrimRight(raw, "\n"), []byte("\n")) {
		var m struct {
			Step string `json:"step"`
		}
		if json.Unmarshal(l, &m) == nil && m.Step == "replan" {
			continue
		}
		kept = append(kept, l)
	}
	body := bytes.Join(kept, []byte("\n"))
	if len(kept) > 0 {
		body = append(body, '\n')
	}
	f.putTimeline("p", body)
}

// confirm confirms the spec of revision n, as a human's answer does.
func (f *replanFiling) confirm(n int) {
	f.t.Helper()
	ctx := context.Background()
	if _, _, err := f.pg.PutPlanConfirmation(ctx, "p", n, factoryd.PlanQuestion{Text: "Confirmation of the spec"}); err != nil {
		f.t.Fatal(err)
	}
	if err := f.pg.AnswerPlanQuestion(ctx, "p", n, 1, factoryd.DecisionConfirm, "", "alice"); err != nil {
		f.t.Fatal(err)
	}
}
