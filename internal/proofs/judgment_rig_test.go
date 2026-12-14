package proofs_test

import (
	"database/sql"

	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const redMessage = "Failed\nwant 400, got 404"

// stored is a criterion's proof row: its test written at main and run there.
func stored(id, result, output string) factoryd.PlanProof {
	return factoryd.PlanProof{Round: 1, ID: id, Origin: factoryd.ProofOriginCriterion, Criterion: id, Claim: "claim of " + id, Inputs: "inputs of " + id, Expected: "expected of " + id,
		Path: "proofs/" + id + "/" + id + "_test.go", Suite: "./proofs/" + id, Name: "Test" + id, Code: "package " + id, Result: result, Output: output}
}

// holdout is the extra promise key_log's proof row at idx.
func holdout(idx int, id, claim string) factoryd.PlanProof {
	return factoryd.PlanProof{Idx: idx, Round: 1, Origin: factoryd.ProofOriginHoldout, ID: id, Claim: claim, Inputs: "three turns of key 7", Expected: "three log rows",
		State: factoryd.ProofOkayed, Path: "proofs/key_log/key_log_test.go", Suite: "./proofs/key_log", Name: "TestKeyLog", Code: "package key_log"}
}

// judgedPlan is the plan the judgment reads: its cards and their briefs.
func judgedPlan() factoryd.Plan {
	p := atMainPlan()
	p.Spec, p.Outline = &factoryd.Spec{Outcome: "the spec of the plan"}, []string{"the outline of the plan"}
	p.Cards[0].Brief = "Lay out internal/server.New"
	return p
}

// judgedRig is a plan at status with its cards and its proofs filed and
// stored, the holdouts first.
func judgedRig(t *testing.T, status string, criteria []factoryd.PlanProof, holdouts ...factoryd.PlanProof) *rig {
	t.Helper()
	ctx := context.Background()
	r := newRig(t, false)
	closeOtherPlans(t)
	for i := int64(0); i < r.n; i++ {
		r.fj.AddIssue(r.repo, r.fj.BotUser, "earlier", "an issue that keeps the plan's number unique in the shared database")
	}
	issue := r.fj.AddIssue(r.repo, r.fj.BotUser, "plan", "the plan", "plan", "state/"+status)
	id := planOf(r)
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: id, Kind: "agent", Track: policy.TrackPlan, Status: status, Repository: r.repo, IssueNumber: issue.Number,
		RequiredCapabilities: []string{policy.ClassCoder}, BudgetEUR: 5}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.AddPlanRevision(ctx, id, mustMarshal(judgedPlan()), "sha1"); err != nil {
		t.Fatal(err)
	}
	r.cardOf("c-"+r.task, "sizes", factoryd.SourcePlan)
	if len(holdouts) > 0 {
		if _, err := r.pg.PutPlanProofs(ctx, id, 1, holdouts); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.pg.FilePlanProofs(ctx, id, append(slices.Clone(criteria), holdouts...)); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.StorePlanProofs(ctx, id); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *rig) monitor() *factoryd.Monitor {
	return &factoryd.Monitor{Store: r.pg, Runner: r.runner, Policy: func() policy.Tree { return r.cfg.Policy().Tree }}
}

// closeOtherPlans makes the plans and cases earlier tests of the package
// left in the shared database inert, so the passes read the rig's plan
// alone and no leftover case asks the model.
func closeOtherPlans(t *testing.T) {
	t.Helper()
	db, err := sql.Open("pgx", schematest.DSN(t, "proofs"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{`UPDATE cases SET status = 'withdrawn' WHERE status NOT IN ('resolved', 'withdrawn')`, `UPDATE tasks SET track = 'direct' WHERE track = 'plan'`, `INSERT INTO monitor_cursor (event_id) SELECT 0 WHERE NOT EXISTS (SELECT 1 FROM monitor_cursor)`, `UPDATE monitor_cursor SET event_id = (SELECT coalesce(max(id), 0) FROM events)`} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

// pass is the pass over the open plans, which judges the plan's proofs.
func (r *rig) pass() { r.runner.CriteriaPass(context.Background()) }

// judgedOf is the plan's rows as "id judgment blocker flag".
func (r *rig) judgedOf(t *testing.T) []string {
	t.Helper()
	rows, err := r.pg.PlanProofs(context.Background(), planOf(r))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, pp := range rows {
		out = append(out, strings.Join([]string{pp.ID, pp.Judgment, pp.Blocker, pp.Flag}, " "))
	}
	return out
}

// judgedEvents are the plan's proofs_judged events.
func (r *rig) judgedEvents(t *testing.T) []kernel.Event {
	t.Helper()
	events, err := r.pg.TaskEventsOfKind(context.Background(), planOf(r), factoryd.EventProofsJudged, 50)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(events, func(a, b kernel.Event) int { return cmp.Compare(a.ID, b.ID) })
	return events
}

func detailJSON(e kernel.Event) string {
	b, _ := json.Marshal(e.Detail)
	return string(b)
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func (r *rig) planTask(t *testing.T) kernel.Task {
	t.Helper()
	p, ok, err := r.pg.Task(context.Background(), planOf(r))
	if err != nil || !ok {
		t.Fatalf("the plan: %v, %v", ok, err)
	}
	return p
}

// steps are the plan's timeline lines of step, oldest first.
func (r *rig) steps(t *testing.T, step string) []map[string]any {
	t.Helper()
	body, err := r.objects.Get(context.Background(), "sessions/"+planOf(r)+"/timeline.jsonl")
	if err != nil {
		return nil
	}
	var out []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(body), []byte("\n")) {
		var m map[string]any
		if json.Unmarshal(line, &m) == nil && m["step"] == step {
			out = append(out, m)
		}
	}
	return out
}

// reopens lets the runner reopen the plan its replan sends back to the planner.
func (r *rig) reopens() {
	r.cfg.Workflows = reopenWorkflows{pg: r.pg}
	r.build()
}

// reopenWorkflows moves a reopened plan to queued, as the workflow does.
type reopenWorkflows struct {
	factoryd.Workflows
	pg *factoryd.PGStore
}

func (w reopenWorkflows) Reopen(ctx context.Context, id, _ string, _ factoryd.TaskSignal) error {
	return w.pg.TransitionTask(ctx, id, []string{"done", "failed", "queued"}, "queued")
}

// judgeRows stores the judgment of rows as the review model gave it.
func (r *rig) judgeRows(t *testing.T, rows ...factoryd.PlanProof) {
	t.Helper()
	all, err := r.pg.PlanProofs(context.Background(), planOf(r))
	if err != nil {
		t.Fatal(err)
	}
	for i := range all {
		for _, row := range rows {
			if row.ID == all[i].ID {
				all[i].Judgment, all[i].JudgmentReason = row.Judgment, row.JudgmentReason
			}
		}
	}
	if err := r.pg.JudgePlanProofs(context.Background(), planOf(r), all); err != nil {
		t.Fatal(err)
	}
}

// flagCases are the plan's cases of monitor flag flag, raised by a pass of the monitor.
func (r *rig) flagCases(t *testing.T, flag string) []factoryd.Case {
	t.Helper()
	ctx := context.Background()
	if err := r.monitor().Pass(ctx); err != nil {
		t.Fatalf("monitor pass: %v", err)
	}
	cases, err := r.pg.CasesOf(ctx, planOf(r))
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(cases, func(c factoryd.Case) bool { return c.Facts["flag"] != flag })
}

// atLevel sets the project's autonomy to level, the merge rule as the level's.
func (r *rig) atLevel(t *testing.T, level string) {
	t.Helper()
	v := r.cfg.Policy()
	name, p, ok := v.ProjectOf(r.repo)
	if !ok {
		t.Fatal("the policy names no project of the rig's repository")
	}
	p.Autonomy, p.MergeRule = level, policy.MergeHuman
	if level == policy.AutonomyFullAuto {
		p.Autonomy, p.MergeRule = policy.AutonomyAutonomous, policy.MergeAuto
	}
	projects := map[string]policy.ProjectConfig{}
	for k, c := range v.Projects {
		projects[k] = c
	}
	projects[name] = p
	v.Projects = projects
	r.cfg.Policy = func() policy.Version { return v }
	r.build()
}
