package planning_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

const plancTask = "t-plan"

// plancWorld is a world holding the running plan card t-plan on issue 1 of
// linkshort.
func plancWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	w.withCompletion()
	w.ensureLabels(policy.Tracks{})
	w.f.AddIssue(repo, "alice", "Link shortener", "Build a link shortener.")
	w.create(kernel.Task{ID: plancTask, Kind: "agent", Status: "running", Track: policy.TrackPlan, Process: "spec", Repository: repo,
		IssueNumber: 1, Author: "alice", AuthorWriter: true, Priority: 2, Objective: "Link shortener\n\nBuild a link shortener."})
	return w
}

// plancParts are the filings a first path takes of p, in order: the keys of
// each step's answer, the cards without factoryd's stamps.
func plancParts(t *testing.T, p plans.Plan, steps ...string) []json.RawMessage {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(b, &all); err != nil {
		t.Fatal(err)
	}
	var cards []map[string]json.RawMessage
	if err := json.Unmarshal(all["cards"], &cards); err != nil {
		t.Fatal(err)
	}
	for _, c := range cards {
		delete(c, "round")
		delete(c, "companions")
	}
	all["cards"], _ = json.Marshal(cards)
	var out []json.RawMessage
	for _, step := range steps {
		keys := map[string][]string{
			"planner-spec":     {"spec", "summary"},
			"planner-criteria": {"criteria"},
			"planner-cards":    {"outline", "cards", "questions"},
			"planner-replan":   {"spec", "summary", "outline", "criteria", "cards", "questions"},
		}[step]
		part := map[string]json.RawMessage{}
		for _, k := range keys {
			if v, ok := all[k]; ok {
				part[k] = v
			}
		}
		b, _ := json.Marshal(part)
		out = append(out, b)
	}
	return out
}

// plancFile files p on a first path (spec, criteria, cards) and returns the
// last filing's result.
func (w *world) plancFile(p plans.Plan) (plans.PlanResult, error) {
	w.t.Helper()
	steps := []string{"planner-spec", "planner-criteria", "planner-cards"}
	return w.plancFileSteps(p, steps...)
}

func (w *world) plancFileSteps(p plans.Plan, steps ...string) (plans.PlanResult, error) {
	w.t.Helper()
	var res plans.PlanResult
	for i, part := range plancParts(w.t, p, steps...) {
		var err error
		if res, err = w.runner.FilePart(context.Background(), plancTask, steps[i], part); err != nil || len(res.Findings) > 0 {
			return res, err
		}
	}
	return res, nil
}

// plancCards are the plan's filed cards, by key.
func (w *world) plancCards() map[string]kernel.Task {
	w.t.Helper()
	cards, err := w.pg.PlanCards(context.Background(), plancTask)
	if err != nil {
		w.t.Fatal(err)
	}
	out := map[string]kernel.Task{}
	for _, c := range cards {
		out[c.PlanKey] = c
	}
	return out
}

// plancReplan records a person's replan of revision on the plan's timeline.
func (w *world) plancReplan(revision int, comment string, extra map[string]any) {
	w.t.Helper()
	detail := map[string]any{"origin": kernel.ReplanPerson, "by": "ana", "comment": comment, "revision": revision}
	for k, v := range extra {
		detail[k] = v
	}
	tl := &factoryd.Timeline{Objects: w.objects}
	if err := tl.Append(context.Background(), plancTask, "replan", detail); err != nil {
		w.t.Fatal(err)
	}
}

// plancFileReplan files p under the pending replan: a take-off first, through
// the revert step, when p names cards to take off main.
func (w *world) plancFileReplan(p plans.Plan) (plans.PlanResult, error) {
	w.t.Helper()
	ctx := context.Background()
	if len(p.TakeOffMain) > 0 {
		var cards []map[string]string
		for _, k := range p.TakeOffMain {
			cards = append(cards, map[string]string{"key": k, "reason": p.TakeOffReasons[k]})
		}
		part, _ := json.Marshal(map[string]any{"cards": cards})
		if res, err := w.runner.FilePart(ctx, plancTask, "planner-revert", part); err != nil || len(res.Findings) > 0 {
			return res, err
		}
	}
	return w.plancFileSteps(p, "planner-replan")
}

// plancFiled files p as revision 1 and its cards, the plan task running on.
func (w *world) plancFiled(p plans.Plan) plans.PlanRef {
	w.t.Helper()
	if res, err := w.plancFile(p); err != nil || res.Revision != 1 || len(res.Findings) != 0 {
		w.t.Fatalf("revision 1: %+v, %v", res, err)
	}
	w.confirmSpec(plancTask, 1)
	ref, err := w.requestPlan(plancTask, 1)
	if err != nil {
		w.t.Fatal(err)
	}
	return ref
}
