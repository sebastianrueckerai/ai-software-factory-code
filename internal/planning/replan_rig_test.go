package planning_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// replanWorkflows records every reopen with its signal and fails the first
// replanFails of them.
type replanWorkflows struct {
	*workflows
	mu      sync.Mutex
	fails   int
	reopens []replanReopen
}

type replanReopen struct {
	ID, Signal string
	Sig        factoryd.TaskSignal
}

func (r *replanWorkflows) Reopen(_ context.Context, id, signal string, sig factoryd.TaskSignal) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fails > 0 {
		r.fails--
		return fmt.Errorf("temporal is down")
	}
	r.reopens = append(r.reopens, replanReopen{id, signal, sig})
	return nil
}

func (r *replanWorkflows) reopened() []replanReopen {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.reopens)
}

// replanFx is a world over plan p (issue 1, one session used) in a status
// with revisions stored, its card c (issue 2, running), the sibling s (issue
// 3) waiting on c, and d (issue 4), a card c delegated, waiting on c too.
// The issues carry the waits, and every task has its empty timeline.
type replanFx struct {
	*world
	wf *replanWorkflows
	tl *factoryd.Timeline
}

// replanBase is a world with eight issues of the repository, its labels, a runner whose workflows record the reopens, and
// the timeline of the tasks a test creates.
func replanBase(t *testing.T) *replanFx {
	t.Helper()
	w := newWorld(t)
	x := &replanFx{world: w, wf: &replanWorkflows{workflows: w.wf}}
	x.world.cfg.Workflows = x.wf
	x.withCompletion()
	x.exec(`DELETE FROM holds; DELETE FROM plan_drafts`)
	x.tl = &factoryd.Timeline{Objects: w.objects, Events: w.pg, Store: w.pg}
	for i, name := range []string{factoryd.LabelAgent, "plan", "state/queued", "state/running", "state/done", "state/failed", "state/waiting-human", "state/closed"} {
		w.f.Repo(repo).Labels = append(w.f.Repo(repo).Labels, forgetest.Label{ID: int64(100 + i), Name: name})
	}
	for _, title := range []string{"the plan", "api", "ui", "api work", "db", "docs", "ops", "fix"} {
		w.f.AddIssue(repo, "alice", title, "", factoryd.LabelAgent)
	}
	return x
}

func replanWorld(t *testing.T, status string, revisions int) *replanFx {
	t.Helper()
	x := replanBase(t)
	w, ctx := x.world, context.Background()
	for _, n := range []int64{3, 4} {
		w.f.Issue(repo, n).DependsOn = append(w.f.Issue(repo, n).DependsOn, forgetest.IssueRef{Repo: repo, Number: 2})
	}
	w.f.Issue(repo, 1).Labels = append(w.f.Issue(repo, 1).Labels, "plan", "state/"+status)
	w.create(kernel.Task{ID: "p", Kind: "agent", Track: policy.TrackPlan, Source: "webhook", Repository: repo, IssueNumber: 1,
		Status: status, BudgetEUR: 5, Usage: kernel.TaskUsage{Attempts: 1}})
	for _, c := range []kernel.Task{
		{ID: "c", PlanKey: "api", IssueNumber: 2, Status: "running"},
		{ID: "s", PlanKey: "ui", IssueNumber: 3, Status: "waiting-deps"},
	} {
		c.Kind, c.Track, c.Source, c.Parent, c.Repository = "agent", policy.TrackDirect, factoryd.SourcePlan, "p", repo
		w.create(c)
	}
	w.create(kernel.Task{ID: "d", Kind: "agent", Track: policy.TrackDirect, Source: factoryd.SourceDelegate, Parent: "c", Repository: repo,
		IssueNumber: 4, Status: "waiting-deps"})
	for _, waiter := range []string{"s", "d"} {
		if err := w.pg.AddTaskDeps(ctx, waiter, []string{"c"}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range revisions {
		if _, err := w.pg.AddPlanRevision(ctx, "p", json.RawMessage(`{}`), fmt.Sprint("sha-", i+1)); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"p", "c", "s", "d"} {
		x.putTimeline(id, nil)
	}
	return x
}

func (x *replanFx) putTimeline(id string, body []byte) {
	x.t.Helper()
	if err := x.objects.Put(context.Background(), "sessions/"+id+"/timeline.jsonl", body); err != nil {
		x.t.Fatal(err)
	}
}

// replanLines are task id's timeline lines of step, oldest first.
func (x *replanFx) lines(id, step string) []map[string]any {
	x.t.Helper()
	raw, err := x.objects.Get(context.Background(), "sessions/"+id+"/timeline.jsonl")
	if err != nil {
		x.t.Fatal(err)
	}
	var out []map[string]any
	for _, l := range bytes.Split(raw, []byte("\n")) {
		var m map[string]any
		if json.Unmarshal(l, &m) == nil && m["step"] == step {
			out = append(out, m)
		}
	}
	return out
}

func (x *replanFx) append(id, step string, detail map[string]any) {
	x.t.Helper()
	if err := x.tl.Append(context.Background(), id, step, detail); err != nil {
		x.t.Fatal(err)
	}
}

// deps are the ids task id waits on, sorted.
func (x *replanFx) deps(id string) []string {
	x.t.Helper()
	ds, err := x.pg.Dependencies(context.Background(), id)
	if err != nil {
		x.t.Fatal(err)
	}
	out := make([]string, 0, len(ds))
	for _, d := range ds {
		out = append(out, d.TaskID)
	}
	slices.Sort(out)
	return out
}

// issueDeps are the issue numbers issue n of the repository waits on, sorted.
func (x *replanFx) issueDeps(n int64) []int64 {
	var out []int64
	for _, d := range x.f.Issue(repo, n).DependsOn {
		out = append(out, d.Number)
	}
	slices.Sort(out)
	return out
}

func (x *replanFx) child(id, work string) factoryd.ReplanChildResult {
	x.t.Helper()
	var out factoryd.ReplanChildResult
	if err := x.activity(factoryd.ActivityReplanChild, &out, id, work); err != nil {
		x.t.Fatalf("ReplanChild(%s): %v", id, err)
	}
	return out
}

// exec runs a statement over the tasks table, for a state the tests cannot reach through an activity.
func (x *replanFx) exec(query string, args ...any) {
	x.t.Helper()
	if _, err := x.pg.DB().ExecContext(context.Background(), query, args...); err != nil {
		x.t.Fatal(err)
	}
}

// steps are plan id's replan steps, oldest first, their times checked to be
// set and then zeroed so a step compares by value.
func (x *replanFx) steps(id string) []factoryd.ReplanStep {
	x.t.Helper()
	var out []factoryd.ReplanStep
	for _, m := range x.lines(id, "replan") {
		raw, _ := json.Marshal(m)
		var s factoryd.ReplanStep
		if err := json.Unmarshal(raw, &s); err != nil {
			x.t.Fatal(err)
		}
		if s.Time.IsZero() {
			x.t.Fatalf("replan step %v has no time", m)
		}
		s.Time = time.Time{}
		out = append(out, s)
	}
	return out
}

// closePlan records the close of plan id, as a person's close or the criteria's does.
func (x *replanFx) closePlan(id string) {
	x.t.Helper()
	if _, err := x.pg.Record(context.Background(), kernel.Event{Repository: repo, TaskID: id, Kind: factoryd.EventPlanClosed,
		Actor: "sebastian", Via: factoryd.ViaFactoryd}); err != nil {
		x.t.Fatal(err)
	}
}

// callAt is the index of the first call of calls that starts with prefix, -1 for none.
func replanCallAt(calls []string, prefix string) int {
	return slices.IndexFunc(calls, func(c string) bool { return strings.HasPrefix(c, prefix) })
}

// tryChild is ReplanChild's activity with its error returned.
func (x *replanFx) tryChild(id, work string) (factoryd.ReplanChildResult, error) {
	var out factoryd.ReplanChildResult
	err := x.activity(factoryd.ActivityReplanChild, &out, id, work)
	return out, err
}

// setStatus puts task id in status, with the finish time a final one needs.
func (x *replanFx) setStatus(id, status string) {
	x.t.Helper()
	x.exec(`UPDATE tasks SET status = $2, finished_at = CASE WHEN $2 IN ('done', 'failed', 'closed', 'merged') THEN now() ELSE NULL END WHERE id = $1`, id, status)
}

// revisions stores plan p's revisions, oldest first.
func (x *replanFx) revisions(plans ...string) {
	x.t.Helper()
	for i, plan := range plans {
		if _, err := x.pg.AddPlanRevision(context.Background(), "p", json.RawMessage(plan), fmt.Sprint("rev-", i+1)); err != nil {
			x.t.Fatal(err)
		}
	}
}

// startedAt has card id start against plan revision n.
func (x *replanFx) startedAt(id string, n int) {
	x.t.Helper()
	x.exec(`UPDATE tasks SET plan_revision = $2 WHERE id = $1`, id, n)
}

// cards adds cards of plan p: id, plan key, issue number, status and the revision they started at.
func (x *replanFx) card(id, key string, issue int64, status string, revision int) {
	x.t.Helper()
	x.world.create(kernel.Task{ID: id, Kind: "agent", Track: policy.TrackDirect, Source: factoryd.SourcePlan, Parent: "p", Repository: repo,
		PlanKey: key, IssueNumber: issue, Status: "queued", PlanRevision: revision})
	x.setStatus(id, status)
	x.putTimeline(id, nil)
}

func (x *replanFx) stopped() factoryd.ReplanWait {
	x.t.Helper()
	var out factoryd.ReplanWait
	if err := x.activity(factoryd.ActivityReplanStopped, &out, "p"); err != nil {
		x.t.Fatalf("ReplanStopped: %v", err)
	}
	return out
}

// startCards has c start against revision 1 and adds w (issue 5, waiting for a person, started, s waiting on it too),
// m (issue 6, merged) and x (issue 7, started, closing) to the plan.
func (x *replanFx) startCards() {
	x.t.Helper()
	x.startedAt("c", 1)
	x.card("w", "db", 5, "waiting-human", 1)
	x.card("m", "docs", 6, "merged", 1)
	x.exec(`UPDATE tasks SET merge_commit = 'm1' WHERE id = 'm'`)
	x.card("x", "ops", 7, "closing", 1)
	if err := x.pg.AddTaskDeps(context.Background(), "s", []string{"w"}); err != nil {
		x.t.Fatal(err)
	}
}

// finalReason is the reason of card id's one final step, "" for none.
func (x *replanFx) finalReason(id string) (state, reason string) {
	x.t.Helper()
	ls := x.lines(id, "final")
	if len(ls) != 1 {
		return "", ""
	}
	state, _ = ls[0]["state"].(string)
	reason, _ = ls[0]["reason"].(string)
	return state, reason
}

func (x *replanFx) replan(id string, ask factoryd.ReplanAsk) (string, error) {
	x.t.Helper()
	return x.runner.Replan(context.Background(), id, ask)
}

// pending is plan p in status with revision 2, c started, and a cut's replan pending on its timeline, the plan's issue closed.
func replanPending(t *testing.T, status string) *replanFx {
	t.Helper()
	x := replanWorld(t, status, 2)
	x.startedAt("c", 1)
	x.append("p", "replan", map[string]any{"origin": factoryd.ReplanCut, "card": "c", "stops": []string{"c"}, "revision": 2})
	x.f.Close(repo, 1, "alice")
	return x
}

// screening gives card id a screening_suspect case at a person with its face on the issue.
func (x *replanFx) screening(id string) {
	x.t.Helper()
	ctx := context.Background()
	c, _, err := x.pg.OpenCase(ctx, factoryd.Case{TaskID: id, Kind: factoryd.CaseScreeningSuspect, Problem: "the screening found this issue unsafe"})
	if err != nil {
		x.t.Fatal(err)
	}
	if _, err := x.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: c.ID, Rung: 1, Actor: "rule", Found: "nothing a rule decides", Outcome: factoryd.StepHandedUp}); err != nil {
		x.t.Fatal(err)
	}
	if err := x.pg.ToHuman(ctx, c.ID); err != nil {
		x.t.Fatal(err)
	}
	if _, err := x.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: c.ID, Rung: 3, Actor: factoryd.FactoryDecider, CommentID: 606, Outcome: factoryd.StepHandedUp}); err != nil {
		x.t.Fatal(err)
	}
}

// humanCase opens kind's case on task id and hands it to a person.
func (x *replanFx) humanCase(id string, kind factoryd.CaseKind, problem string) factoryd.Case {
	x.t.Helper()
	ctx := context.Background()
	c, _, err := x.pg.OpenCase(ctx, factoryd.Case{TaskID: id, Kind: kind, Problem: problem})
	if err != nil {
		x.t.Fatal(err)
	}
	if _, err := x.pg.AppendCaseStep(ctx, factoryd.CaseStep{CaseID: c.ID, Rung: 1, Actor: "rule", Found: "nothing a rule decides", Outcome: factoryd.StepHandedUp}); err != nil {
		x.t.Fatal(err)
	}
	if err := x.pg.ToHuman(ctx, c.ID); err != nil {
		x.t.Fatal(err)
	}
	return c
}
