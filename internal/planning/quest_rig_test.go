package planning_test

import (
	"context"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// questQuestions are two open questions, of two and three choices.
func questQuestions() []factoryd.PlanQuestion {
	return []factoryd.PlanQuestion{
		{Text: "How often does the checker probe a site?", Choices: []string{"60 seconds", "5 minutes", "1 hour"}, Recommended: "60 seconds",
			Grounds: "a minute catches an outage soon enough", Changes: []string{"A probe a minute.", "A probe every five minutes.", "A probe an hour."}},
		{Text: "How long are the results kept?", Choices: []string{"7 days", "30 days"}, Recommended: "30 days",
			Grounds: "a month shows a trend", Changes: []string{"A week of history.", "A month of history."}},
	}
}

// questTask stores the running plan card t-plan on issue 1 of the project,
// with its empty timeline.
func questTask(w *world) kernel.Task {
	w.t.Helper()
	w.ensureLabels(policy.Tracks{})
	w.f.AddIssue("linkshort/linkshort", "alice", "Link shortener", "Build a link shortener.")
	if err := w.objects.Put(context.Background(), "sessions/t-plan/timeline.jsonl", []byte("\n")); err != nil {
		w.t.Fatal(err)
	}
	w.withGateway()
	return w.create(kernel.Task{ID: "t-plan", Kind: "agent", Status: "running", Track: policy.TrackPlan, Process: "spec", Repository: "linkshort/linkshort",
		IssueNumber: 1, Author: "alice", AuthorWriter: true, Priority: 2, BudgetEUR: 2, Objective: "Link shortener\n\nBuild a link shortener."})
}

// questFile files p through the three parts of the first path, as a
// planner's sessions file them, and returns the first refusal or the stored
// revision.
func questFile(w *world, p factoryd.Plan) (factoryd.PlanResult, error) {
	w.t.Helper()
	questRun(w)
	steps := []string{"planner-spec", "planner-criteria", "planner-cards"}
	if _, ok, err := w.pg.PlanRevision(context.Background(), plancTask, 0); err != nil {
		w.t.Fatal(err)
	} else if ok {
		steps = []string{"planner-replan"}
	}
	return w.plancFileSteps(p, steps...)
}

// questFiled files p as revision 1 of t-plan and runs RequestPlan on it.
func questRequest(w *world, p factoryd.Plan) factoryd.PlanRef {
	w.t.Helper()
	questTask(w)
	if res, err := questFile(w, p); err != nil || len(res.Findings) > 0 || res.Revision != 1 {
		w.t.Fatalf("filing: %+v (%v)", res, err)
	}
	var ref factoryd.PlanRef
	if err := w.activity(factoryd.ActivityRequestPlan, &ref, "t-plan", 1, int64(7)); err != nil {
		w.t.Fatal(err)
	}
	return ref
}

// questRun puts a waiting plan t-plan back to running, as the planner's
// next session finds it.
func questRun(w *world) {
	w.t.Helper()
	if _, err := w.pg.DB().ExecContext(context.Background(), `UPDATE tasks SET status = 'running' WHERE id = 't-plan' AND status = 'waiting-human'`); err != nil {
		w.t.Fatal(err)
	}
}
