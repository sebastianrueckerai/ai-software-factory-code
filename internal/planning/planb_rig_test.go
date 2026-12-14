package planning_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// planbRun is the task workflow run against the world's real activities: only
// the pod-bound ones (a coding session, a planner session) are answered by
// the test; every other activity runs on the real store, Forgejo and timeline.
type planbRun struct {
	w   *world
	env *testsuite.TestWorkflowEnvironment
	id  string

	mu       sync.Mutex
	sessions []planbSession
	plans    [][]string
	// at are when each activity began, by name, after the run began
	at map[string][]time.Duration
}

// planbTask is the task a run works on: its plan card or direct card.
func (w *world) planbRunOf(id string) *planbRun { return w.planbRunOver(id, w.pg) }

// planbRunOver is planbRunOf with the runner's store replaced by store.
func (w *world) planbRunOver(id string, store factoryd.Store) *planbRun {
	w.t.Helper()
	var suite testsuite.WorkflowTestSuite
	r := &planbRun{w: w, env: suite.NewTestWorkflowEnvironment(), id: id, at: map[string][]time.Duration{}}
	r.env.SetWorkerOptions(worker.Options{DeadlockDetectionTimeout: time.Minute})
	began := r.env.Now()
	r.env.SetOnActivityStartedListener(func(info *activity.Info, _ context.Context, _ converter.EncodedValues) {
		r.mu.Lock()
		r.at[info.ActivityType.Name] = append(r.at[info.ActivityType.Name], r.env.Now().Sub(began))
		r.mu.Unlock()
	})
	w.planbCompletion(store)
	r.env.RegisterWorkflowWithOptions(factoryd.TaskWorkflow{Config: w.runner.WorkflowConfig}.Run, workflow.RegisterOptions{Name: "TaskWorkflow"})
	w.runner.RegisterActivities(r.env)
	return r
}

// planbCompletion rebuilds the world's runner with the completion path a
// finishing card needs: its Forgejo tokens revoked, its keys blocked at a
// LiteLLM that has none.
func (w *world) planbCompletion(store factoryd.Store) {
	w.t.Helper()
	r, err := factoryd.NewRunner(w.cfg, store, w.kubeC, w.fj,
		&factoryd.Completion{Store: w.pg, Forgejo: w.fj, LiteLLM: litellmKeys(w.t)}, w.objects, &factoryd.SupervisorModel{})
	if err != nil {
		w.t.Fatal(err)
	}
	w.runner = r
}

// run executes the workflow to its end and returns its final state.
func (r *planbRun) run() string {
	r.w.t.Helper()
	r.env.ExecuteWorkflow("TaskWorkflow", r.id)
	if !r.env.IsWorkflowCompleted() {
		r.w.t.Fatal("the workflow did not complete")
	}
	if err := r.env.GetWorkflowError(); err != nil {
		r.w.t.Fatalf("workflow: %v", err)
	}
	var final string
	if err := r.env.GetWorkflowResult(&final); err != nil {
		r.w.t.Fatal(err)
	}
	return final
}

func (r *planbRun) signalAfter(d time.Duration, name string, sig factoryd.TaskSignal) {
	r.env.RegisterDelayedCallback(func() { r.env.SignalWorkflow(name, sig) }, d)
}

// planbSession is what one planner session was given.
type planbSession struct {
	Findings []string
	Info     []string
	Comments []int64
	Model    string
}

// planbAnswer is a planner session's answer.
type planbAnswer func(s planbSession) factoryd.PlanResult

// planner answers the planner sessions in order (the last repeats), each
// after took of agent time, and records what each was given.
func (r *planbRun) planner(took time.Duration, answers ...planbAnswer) {
	n := 0
	r.env.OnActivity(factoryd.ActivityRunPlan, mock.Anything, r.id, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything, mock.Anything).Return(
		func(ctx context.Context, taskID, model string, pin int64, findings []string, room, added time.Duration, info []string, comments []int64, remaining time.Duration, roomWaited bool) (factoryd.PlanResult, error) {
			r.mu.Lock()
			s := planbSession{Findings: findings, Info: info, Comments: comments, Model: model}
			r.sessions = append(r.sessions, s)
			a := answers[min(n, len(answers)-1)]
			n++
			r.mu.Unlock()
			return a(s), nil
		}).After(took)
}

// planbStores is a planner answer that stores plan as the next revision.
func (r *planbRun) planbStores(plan factoryd.Plan) planbAnswer {
	return func(planbSession) factoryd.PlanResult {
		raw, err := json.Marshal(plan)
		if err != nil {
			r.w.t.Error(err)
		}
		sha := fmt.Sprintf("%x", sha256.Sum256(raw))
		n, err := r.w.pg.AddPlanRevision(context.Background(), r.id, raw, sha)
		if err != nil {
			r.w.t.Error(err)
		}
		return factoryd.PlanResult{Revision: n, SHA256: sha}
	}
}

// planbSays is a planner answer of findings: the plan the session wrote was invalid.
func planbSays(findings ...string) planbAnswer {
	return func(planbSession) factoryd.PlanResult { return factoryd.PlanResult{Findings: findings} }
}

// planbGiven are the findings each planner session was given.
func (r *planbRun) planbGiven() [][]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out [][]string
	for _, s := range r.sessions {
		out = append(out, s.Findings)
	}
	return out
}

// planbCard files card id on a fresh issue of the fake Forgejo.
func (w *world) planbCard(t kernel.Task) kernel.Task {
	w.t.Helper()
	proc, ok := w.version.Tree.Processes["spec"]
	if !ok {
		w.t.Fatal("no process spec")
	}
	if _, err := w.fj.EnsureLabels(context.Background(), "linkshort", "linkshort", factoryd.ProjectIssueLabels(proc.Tracks)); err != nil {
		w.t.Fatal(err)
	}
	is := w.f.AddIssue(repo, t.Author, "Link shortener", "Build a link shortener.")
	t.Kind, t.Process, t.Repository, t.IssueNumber, t.AuthorWriter, t.Priority = "agent", "spec", repo, is.Number, true, 2
	if t.Objective == "" {
		t.Objective = "Link shortener\n\nBuild a link shortener."
	}
	if t.BudgetEUR == 0 {
		t.BudgetEUR = 5
	}
	return w.create(t)
}

// planbConfirmSpec has a human confirm the spec of revision n of plan task id,
// as the answer does: a plan whose spec reads alike asks no question again.
func (w *world) planbConfirmSpec(id string, n int) {
	if _, _, err := w.pg.PutPlanConfirmation(context.Background(), id, n, factoryd.PlanQuestion{Text: "Confirmation of the spec"}); err != nil {
		w.t.Error(err)
	}
	if err := w.pg.AnswerPlanQuestion(context.Background(), id, n, 1, factoryd.DecisionConfirm, "", "alice"); err != nil {
		w.t.Error(err)
	}
}

// planbEarlier stores an earlier revision of plan task id whose spec a human
// confirmed: a later revision of the same spec asks no question about it.
func (w *world) planbEarlier(id string) {
	w.t.Helper()
	p := testPlan()
	p.Summary = "An earlier draft."
	raw, err := json.Marshal(p)
	if err != nil {
		w.t.Fatal(err)
	}
	n, err := w.pg.AddPlanRevision(context.Background(), id, raw, fmt.Sprintf("%x", sha256.Sum256(raw)))
	if err != nil {
		w.t.Fatal(err)
	}
	w.planbConfirmSpec(id, n)
}

// planbSteps are the timeline steps of task id with the given names, in order.
func (w *world) planbSteps(id string, names ...string) []map[string]any {
	w.t.Helper()
	b, err := w.objects.Get(context.Background(), "sessions/"+id+"/timeline.jsonl")
	if err != nil {
		return nil
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var e map[string]any
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		if s, _ := e["step"].(string); slices.Contains(names, s) {
			out = append(out, e)
		}
	}
	return out
}

// planbFinal is the final step of task id as "state: reason".
func (w *world) planbFinal(id string) string {
	w.t.Helper()
	steps := w.planbSteps(id, "final")
	if len(steps) == 0 {
		return ""
	}
	last := steps[len(steps)-1]
	return fmt.Sprintf("%v: %v", last["state"], last["reason"])
}

// planbPlanSteps are the plan steps of task id's timeline, one line each.
func (w *world) planbPlanSteps(id string) []string {
	w.t.Helper()
	var out []string
	for _, e := range w.planbSteps(id, "children_created", "plan_revision", "plan_invalid", "plan_refused", "approval_requested") {
		switch e["step"] {
		case "children_created":
			out = append(out, fmt.Sprintf("children_created %v", e["issues"]))
		case "plan_revision":
			out = append(out, fmt.Sprintf("plan_revision %v %v", e["revision"], e["cards"]))
		case "plan_invalid", "plan_refused":
			out = append(out, fmt.Sprintf("%s %v", e["step"], e["findings"]))
		case "approval_requested":
			out = append(out, fmt.Sprintf("approval_requested %v", e["revision"]))
		}
	}
	return out
}

// planbPlanTask files a running plan task by author on its issue.
func (w *world) planbPlanTask(author string) kernel.Task {
	w.t.Helper()
	return w.planbCard(kernel.Task{ID: "t-plan", Status: "running", Track: "plan", Author: author})
}

// planbPlanN is planbPlan with its summary changed, so a plan of the same
// spec is a new revision.
func planbPlanN(n int) factoryd.Plan {
	p := testPlan()
	p.Summary = fmt.Sprintf("%s (draft %d)", p.Summary, n)
	return p
}

// planbComments are the bodies of the comments on task id's issue.
func (w *world) planbComments(t kernel.Task) []string {
	var out []string
	for _, c := range w.f.Issue(repo, t.IssueNumber).Comments {
		out = append(out, c.Body)
	}
	return out
}

// planbAdd stores plan as the next revision of task id under sha, "" for its text's own.
func (w *world) planbAdd(id string, plan factoryd.Plan, sha string) int {
	w.t.Helper()
	raw, err := json.Marshal(plan)
	if err != nil {
		w.t.Fatal(err)
	}
	if sha == "" {
		sha = fmt.Sprintf("%x", sha256.Sum256(raw))
	}
	n, err := w.pg.AddPlanRevision(context.Background(), id, raw, sha)
	if err != nil {
		w.t.Fatal(err)
	}
	return n
}

// planbRequest runs RequestPlan of revision n of task id under the world's policy.
func (w *world) planbRequest(id string, n int) factoryd.PlanRef {
	w.t.Helper()
	var ref factoryd.PlanRef
	if err := w.activity(factoryd.ActivityRequestPlan, &ref, id, n, w.version.ID); err != nil {
		w.t.Fatalf("RequestPlan: %v", err)
	}
	return ref
}

// planbEvents are task id's events of kind, oldest first.
func (w *world) planbEvents(id, kind string) []kernel.Event {
	w.t.Helper()
	evs, err := w.pg.TaskEventsOfKind(context.Background(), id, kind, 100)
	if err != nil {
		w.t.Fatal(err)
	}
	slices.Reverse(evs)
	return evs
}

// planbConfirm has alice confirm the spec question of revision n of plan task id.
func (w *world) planbAnswerFirst(id string, n int, decision, answer string) {
	w.t.Helper()
	if _, _, err := w.pg.PutPlanConfirmation(context.Background(), id, n, factoryd.PlanQuestion{Text: fmt.Sprintf("Confirmation of revision %d", n)}); err != nil {
		w.t.Fatal(err)
	}
	if err := w.pg.AnswerPlanQuestion(context.Background(), id, n, 1, decision, answer, "alice"); err != nil {
		w.t.Fatal(err)
	}
}

// raiseAt has the console's extend raise the card's session cap by n, d into the run.
func (r *planbRun) raiseAt(d time.Duration, n int) {
	r.env.RegisterDelayedCallback(func() { r.planbRaise(n) }, d)
}

func (r *planbRun) planbRaise(n int) {
	if _, err := r.w.pg.DB().Exec(`UPDATE tasks SET raised_sessions = raised_sessions + $2 WHERE id = $1`, r.id, n); err != nil {
		r.w.t.Error(err)
	}
}

// resolveAt has a human extend the card's open case d into the run: the raise,
// then the case_resolved of the case the card then holds open. again names the
// case whose question the resolved case asks again, 0 for none.
func (r *planbRun) resolveAt(d time.Duration, note string, comment, again int64) {
	r.env.RegisterDelayedCallback(func() {
		cases, err := r.w.pg.OpenCasesOf(context.Background(), r.id)
		if err != nil || len(cases) != 1 {
			r.w.t.Errorf("open cases %d (%v), want the one the cap's ask opened", len(cases), err)
			return
		}
		r.planbRaise(1)
		r.env.SignalWorkflow(factoryd.SignalCaseResolved, factoryd.TaskSignal{Author: "sebastian", Comment: comment, Case: &factoryd.CaseSignal{
			CaseID: cases[0].ID, Rung: 3, By: "sebastian", Res: factoryd.Resolution{Action: factoryd.ActExtend, Note: note}, Comment: comment, Again: again}})
	}, d)
}

// planbWaiting is a plan task whose run was healed while its revision 3 waits
// on a human: revision 1 is the same plan with its spec confirmed, revision 2 a
// filler, revision 3 a plan of another spec with a question, asked about by
// RequestPlan, and attempts planner sessions are spent. A planner session that
// stores a plan of revision 1's spec files it by that earlier confirmation.
func (w *world) planbWaiting(attempts int) kernel.Task {
	w.t.Helper()
	plan := w.planbPlanTask("alice")
	w.planbAdd(plan.ID, planbPlanN(1), "")
	w.planbAnswerFirst(plan.ID, 1, factoryd.DecisionConfirm, "")
	w.planbAdd(plan.ID, planbPlanN(2), "")
	other := planbPlanN(3)
	other.Spec.Outcome = "A link shortener with a stats page."
	other.Questions = []factoryd.PlanQuestion{{Text: "Which store?", Choices: []string{"Postgres", "SQLite"}, Recommended: "Postgres", Grounds: "it is there"}}
	if n := w.planbAdd(plan.ID, other, ""); n != 3 {
		w.t.Fatalf("revision %d, want 3", n)
	}
	if ref := w.planbRequest(plan.ID, 0); ref.Revision != 3 || ref.Comment == 0 {
		w.t.Fatalf("RequestPlan(0) = %+v, want revision 3 waiting on its answers", ref)
	}
	if _, err := w.pg.DB().Exec(`UPDATE tasks SET attempts = $2 WHERE id = $1`, plan.ID, attempts); err != nil {
		w.t.Fatal(err)
	}
	return plan
}

// answerAt has by answer revision 3's questions d into the run: its question with
// the first choice and its confirmation with decision, then signals the answer.
func (r *planbRun) answerAt(d time.Duration, by, decision, words string) {
	r.env.RegisterDelayedCallback(func() {
		ctx := context.Background()
		if err := r.w.pg.AnswerPlanQuestion(ctx, r.id, 3, 1, "", "Postgres", by); err != nil {
			r.w.t.Error(err)
		}
		if err := r.w.pg.AnswerPlanQuestion(ctx, r.id, 3, 2, decision, words, by); err != nil {
			r.w.t.Error(err)
		}
		r.env.SignalWorkflow(factoryd.SignalPlanAnswered, factoryd.TaskSignal{Author: by, Revision: 3, Index: 2})
	}, d)
}
