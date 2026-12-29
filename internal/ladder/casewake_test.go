package ladder_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// mergeAsk opens card t-merge's merge request at full auto on a pull request whose head h2 is
// main merged into h1, h1's checks green and h2's pending, the request naming checked as the head
// whose checks hold for h2; it answers the request's case and the two heads.
func mergeAsk(t *testing.T, w *world, checked func(h1 string) string) (c cases.Case, h1, h2 string) {
	t.Helper()
	atLevel(w, policy.AutonomyFullAuto)
	w.task("t-merge", "in-review", func(c *kernel.Task) { c.Source = "" })
	// the card's branch lives on the bot's fork, where the facts read a pending head's commit
	fork := w.fj.BotUser + "/demo-app"
	w.fj.AddRepo(fork, map[string]string{"README.md": "demo\n"})
	h1 = w.fj.Commit(fork, "card", "the card's work", map[string]string{"x.go": "package x\n"})
	h2 = w.fj.Commit(fork, "card", "Merge main into the card", map[string]string{"y.go": "package y\n"})
	pull := w.fj.AddPull(demoRepo, fork, "card", "main", w.fj.BotUser, "the card")
	w.exec(`UPDATE tasks SET pr_number = $1 WHERE id = 't-merge'`, pull.Number)
	w.record("t-merge", kernel.EventModelReview, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"pr": pull.Number, "commit": h1, "verdict": "approve", "reviewed": true})
	w.record("t-merge", kernel.EventStageSkipped, kernel.FactoryDecider, kernel.ViaFactoryd, map[string]any{"stage": "audit", "reason": "the project does not switch the audit on"})
	w.fj.AddStatus(demoRepo, h1, "ci/check", "success")
	w.fj.AddStatus(demoRepo, h2, "ci/check", "pending")
	spec, err := json.Marshal(factoryd.MergeSpec{RiskClass: "normal", HeadSHA: h2, CheckedHead: checked(h1)})
	if err != nil {
		t.Fatal(err)
	}
	id, err := w.pg.OpenApproval(t.Context(), kernel.ApprovalRequest{Kind: kernel.ApprovalMerge, TaskID: "t-merge", Project: demoRepo, PRNumber: pull.Number, Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	w.backdateApproval(id)
	if _, err := w.pg.ReconcileCases(t.Context(), demoRepo); err != nil {
		t.Fatal(err)
	}
	return w.caseByID(mergeID(t, w, id)), h1, h2
}

// After the merge queue's cheap turn the request names the synced head h2, whose checks just
// started, and h1, whose green holds for it as the merge gate reads it: the case reads h1's
// checks, so rung 2's approve_merge goes through at once. A request that names no checked head
// reads h2's own checks, and the approval waits for them, named in the refusal.
func TestAMergeAskAfterACheapTurnReadsTheChecksThatHold(t *testing.T) {
	w := newWorld(t)
	c, h1, _ := mergeAsk(t, w, func(h1 string) string { return h1 })
	card, _, err := w.pg.Task(t.Context(), "t-merge")
	if err != nil {
		t.Fatal(err)
	}
	f, err := w.r.FactsAtCase(t.Context(), card, c)
	if err != nil {
		t.Fatal(err)
	}
	if f.Checks != "green" || f.ChecksHead != h1 {
		t.Fatalf("the case's checks = %q on %q, want green on the checked head %s", f.Checks, f.ChecksHead, h1)
	}
	if !approves(w, c) {
		t.Fatal("rung 2's approve_merge did not reach its merge")
	}

	w = newWorld(t)
	c, _, h2 := mergeAsk(t, w, func(string) string { return "" })
	_, err = w.r.Act(t.Context(), factoryd.ActInput{TaskID: "t-merge", CaseID: c.ID, By: kernel.ChatUser, Via: kernel.ViaFactoryd, Rung: 2, Res: cases.Resolution{Action: cases.ActApproveMerge}})
	var refused factoryd.ErrActRefused
	if want := "the checks on " + h2[:7] + " are pending, not green"; !errors.As(err, &refused) || !strings.Contains(err.Error(), want) {
		t.Fatalf("rung 2's approval on pending checks = %v, want a refusal containing %q", err, want)
	}
}

// approves says rung 2's approve_merge on case c passes the door and reaches its work, the
// console's merge, which the test stands in for.
func approves(w *world, c cases.Case) bool {
	w.t.Helper()
	merged := false
	w.act(factoryd.ActInput{TaskID: "t-merge", CaseID: c.ID, By: kernel.ChatUser, Via: kernel.ViaFactoryd, Rung: 2, Res: cases.Resolution{Action: cases.ActApproveMerge},
		Work: func(context.Context) (int64, error) { merged = true; return 0, nil }})
	return merged
}

// climbsOf are the offers of case id's case_climbed rows, oldest first.
func climbsOf(w *world, id int64) [][]string {
	w.t.Helper()
	var out [][]string
	for _, d := range w.eventRows(kernel.EventCaseClimbed) {
		if d["case_id"] != float64(id) {
			continue
		}
		var offers []string
		for _, o := range d["offers"].([]any) {
			offers = append(offers, o.(string))
		}
		out = append(out, offers)
	}
	return out
}

// A merge case that climbs to rung 2 on pending checks wakes rung 2 with approve_merge not on
// offer. Once the checks turn green, the retake pass hands it to rung 2's wake again, the row
// offering approve_merge, and the approval in that wake goes through. A pass with nothing newly on
// offer writes no row.
func TestAMergeCaseItsWakeCouldNotDecideWakesAgainWhenItsChecksTurnGreen(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	m := w.monitor()
	c, _, h2 := mergeAsk(t, w, func(string) string { return "" })
	if err := m.WakeCases(ctx); err != nil {
		t.Fatal(err)
	}
	climbs := climbsOf(w, c.ID)
	if len(climbs) != 1 || slices.Contains(climbs[0], cases.ActApproveMerge) || !slices.Contains(climbs[0], cases.ActDenyMerge) {
		t.Fatalf("the climbs = %v, want one offering deny_merge and not approve_merge", climbs)
	}
	retake := func() {
		t.Helper()
		if err := m.Retake(ctx); err != nil {
			t.Fatal(err)
		}
	}
	retake()
	if n := len(climbsOf(w, c.ID)); n != 1 {
		t.Fatalf("%d climbs after a pass on pending checks, want the one", n)
	}

	w.fj.AddStatus(demoRepo, h2, "ci/check", "success")
	retake()
	retake()
	climbs = climbsOf(w, c.ID)
	if len(climbs) != 2 || !slices.Contains(climbs[1], cases.ActApproveMerge) {
		t.Fatalf("the climbs after green checks and two passes = %v, want a second one offering approve_merge", climbs)
	}
	if !approves(w, c) {
		t.Fatal("the second wake's approve_merge did not reach its merge")
	}
}

// A case that went to a human while its rung 2 step was in progress is the human's: once its
// checks turn green, the retake pass hands it to rung 2's wake no more.
func TestAMergeCaseAtTheHumanWakesRung2NoMore(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	m := w.monitor()
	c, _, h2 := mergeAsk(t, w, func(string) string { return "" })
	if err := m.WakeCases(ctx); err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE cases SET status = 'at_human', owner_rung = 3, next_wake_at = NULL WHERE id = $1`, c.ID)
	w.fj.AddStatus(demoRepo, h2, "ci/check", "success")
	if err := m.Retake(ctx); err != nil {
		t.Fatal(err)
	}
	if climbs := climbsOf(w, c.ID); len(climbs) != 1 {
		t.Fatalf("the climbs = %v, want the first one alone", climbs)
	}
}

// approve_merge offered in one case's wake silences no later head: the merge request asked
// again on a new head opens a case of its own, whose climb offers approve_merge again.
func TestApproveMergeOfferedOnOneHeadIsOfferedAgainOnTheNext(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	m := w.monitor()
	first, h1, _ := mergeAsk(t, w, func(h1 string) string { return h1 })
	if err := m.WakeCases(ctx); err != nil {
		t.Fatal(err)
	}
	if climbs := climbsOf(w, first.ID); len(climbs) != 1 || !slices.Contains(climbs[0], cases.ActApproveMerge) {
		t.Fatalf("the first case's climbs = %v, want one offering approve_merge", climbs)
	}
	fork := w.fj.BotUser + "/demo-app"
	h3 := w.fj.Commit(fork, "card", "the agent's next change", map[string]string{"z.go": "package z\n"})
	w.fj.AddStatus(demoRepo, h3, "ci/check", "success")
	card, _, err := w.pg.Task(ctx, "t-merge")
	if err != nil {
		t.Fatal(err)
	}
	w.exec(`UPDATE approval_requests SET status = 'superseded' WHERE task_id = 't-merge'`)
	spec, err := json.Marshal(factoryd.MergeSpec{RiskClass: "normal", HeadSHA: h3})
	if err != nil {
		t.Fatal(err)
	}
	id, err := w.pg.OpenApproval(ctx, kernel.ApprovalRequest{Kind: kernel.ApprovalMerge, TaskID: "t-merge", Project: demoRepo, PRNumber: card.PRNumber, Spec: spec})
	if err != nil {
		t.Fatal(err)
	}
	w.backdateApproval(id)
	if _, err := w.pg.ReconcileCases(ctx, demoRepo); err != nil {
		t.Fatal(err)
	}
	next := mergeID(t, w, id)
	if next == first.ID {
		t.Fatalf("the request on %s reuses case %d of %s", h3, next, h1)
	}
	if err := m.WakeCases(ctx); err != nil {
		t.Fatal(err)
	}
	if climbs := climbsOf(w, next); len(climbs) != 1 || !slices.Contains(climbs[0], cases.ActApproveMerge) {
		t.Fatalf("the next case's climbs = %v, want one offering approve_merge", climbs)
	}
}

// Checks that flap wake a case once per action of the step: green offers approve_merge, red
// offers what red offers, and a second round of green and red finds every action offered
// already, so it writes no row.
func TestFlappingChecksWakeACaseOncePerAction(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	m := w.monitor()
	c, _, h2 := mergeAsk(t, w, func(string) string { return "" })
	if err := m.WakeCases(ctx); err != nil {
		t.Fatal(err)
	}
	flip := func() {
		t.Helper()
		for _, state := range []string{"success", "failure"} {
			w.fj.AddStatus(demoRepo, h2, "ci/check", state)
			if err := m.Retake(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	flip()
	after := len(climbsOf(w, c.ID))
	flip()
	if climbs := climbsOf(w, c.ID); len(climbs) != after {
		t.Fatalf("the climbs after a second round = %v, want the %d of the first", climbs, after)
	}
}

// A merge ask that reaches the human says why it is there: "only a human"
// only for a class the policy keeps a human on, the autonomy below full
// auto, and else that the factory agent handed it up, its own words being
// its view on the face. A full-auto hand-up of a merge that is the agent's
// names its reason, which the view says.
func TestAMergeAskAtTheHumanSaysWhyItIsThere(t *testing.T) {
	for _, tc := range []struct{ name, class, level, why string }{
		{"handed up at full auto", "high", policy.AutonomyFullAuto, "The factory agent handed it to a human."},
		{"no answer in time", "high", policy.AutonomyFullAuto, "The factory agent did not answer within 9m."},
		{"a class that keeps a human", policy.ClassRunner, policy.AutonomyFullAuto, "The change touches files the factory's own runner reads, and the factory's rules let only a human merge it."},
		{"a change that keeps a human itself", "high", policy.AutonomyFullAuto, "It changes a file that steers the sessions of the stage's later cards. The factory's rules let only a human merge it."},
		{"below full auto", "high", policy.AutonomyAssisted, "The project's autonomy is assisted, and below full auto only a human merges a change."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newWorld(t)
			ctx := t.Context()
			c, _, _ := mergeAsk(t, w, func(h1 string) string { return h1 })
			atLevel(w, tc.level)
			w.exec(`UPDATE cases SET facts = jsonb_set(facts, '{class}', to_jsonb($2::text)) WHERE id = $1`, c.ID, tc.class)
			if tc.name == "a change that keeps a human itself" {
				w.exec(`UPDATE cases SET facts = jsonb_set(facts, '{kept}', '"It changes a file that steers the sessions of the stage''s later cards."') WHERE id = $1`, c.ID)
			}
			if err := w.monitor().WakeCases(ctx); err != nil {
				t.Fatal(err)
			}
			found := "The diff adds a column; I want a human to read it."
			rec := factoryd.RungTwoRecommendation{Action: cases.ActApproveMerge, Grounds: "The checks are green."}
			const reason = "The factory agent hands it to you: the human's words and the project's documents do not say what is wanted."
			if tc.name == "handed up at full auto" {
				rec = factoryd.RungTwoRecommendation{Reason: factoryd.HandUpIntent}
			}
			if tc.name == "no answer in time" {
				w.exec(`UPDATE case_steps SET due_at = now() - interval '1 minute', started_at = now() - interval '10 minutes' WHERE case_id = $1 AND rung = 2`, c.ID)
				if err := w.monitor().WakeCases(ctx); err != nil {
					t.Fatal(err)
				}
				found = "did not answer"
			} else if _, err := w.r.HandUpRung2(ctx, "t-merge", c.ID, found, rec, nil); err != nil {
				t.Fatal(err)
			}
			var asked map[string]any
			for _, d := range w.eventRows(kernel.EventQuestionAsked) {
				if d["case_id"] == float64(c.ID) {
					asked = d
				}
			}
			if asked == nil || asked["why"] != tc.why || !strings.Contains(fmt.Sprint(asked["info"]), found) ||
				strings.Contains(fmt.Sprint(asked["info"]), reason) != (rec.Reason != "") {
				t.Fatalf("the ask = why %q, info %q; want why %q, the agent's words in its view and its reason when it named one", asked["why"], asked["info"], tc.why)
			}
		})
	}
}
