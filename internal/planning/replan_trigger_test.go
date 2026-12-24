package planning_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// triggerNote names c's pull request, #9 after the world's eight issues, as
// its plan's criteria-gate trigger.
const triggerNote = "card #2's pull request #9 is open and is its plan's criteria-gate trigger: its merge press runs the criteria gate on the card's work"

// triggerWorld is replanWorld over plan p in status, whose one revision
// makes c (key api, started against it) the integration card of a plan
// with criterion k1 unsettled, and whose open pull request is so the
// plan's criteria-gate trigger.
func triggerWorld(t *testing.T, status string) *replanFx {
	t.Helper()
	x := replanWorld(t, status, 0)
	plan := `{"summary":"s","cards":[{"key":"api","role":"integration"},{"key":"ui","role":"feature"}],"criteria":[{"id":"k1","kind":"test"}]}`
	if _, err := x.pg.AddPlanRevision(context.Background(), "p", json.RawMessage(plan), "sha-1"); err != nil {
		t.Fatal(err)
	}
	x.startedAt("c", 1)
	x.f.Commit(repo, "card-c", "api", map[string]string{"api.go": "package api\n"})
	pr := x.f.AddPull(repo, "", "card-c", "main", x.f.BotUser, "api")
	x.exec(`UPDATE tasks SET pr_number = $2 WHERE id = $1`, "c", pr.Number)
	return x
}

func (x *replanFx) replanWait() plans.ReplanWait {
	x.t.Helper()
	var w plans.ReplanWait
	if err := x.activity(stepnames.ActivityReplanStopped, &w, "p"); err != nil {
		x.t.Fatal(err)
	}
	return w
}

// A replan of the trigger card a rung below the human names is a machine
// stop: the plan goes back to its planner, the card runs on for its merge
// press, and the planner waits for no card.
func TestAReplanOfTheTriggerCardBelowTheHumanLeavesItAlive(t *testing.T) {
	for _, by := range []string{kernel.CheckinDecider, kernel.ChatUser, kernel.ArchitectDecider} {
		t.Run(by, func(t *testing.T) {
			x := triggerWorld(t, "done")
			got, err := x.replan("c", factoryd.ReplanAsk{By: by, Comment: "a test of the plan changed"})
			want := "Plan #1 goes back to the planner: no card stops. " + triggerNote + ", so it is left alive for its merge press."
			if err != nil || got != want {
				t.Fatalf("Replan = %q, %v; want %q", got, err, want)
			}
			if steps := x.steps("p"); !reflect.DeepEqual(steps, []plans.ReplanStep{{Origin: kernel.ReplanPerson, By: by, Comment: "a test of the plan changed", Revision: 1}}) {
				t.Fatalf("the plan's replan steps %+v, want %s's with no stop", steps, by)
			}
			if c := x.task("c"); c.Status != "running" {
				t.Fatalf("c %s, want running", c.Status)
			}
			if w := x.replanWait(); !w.Stopped {
				t.Fatalf("the planner waits for %v, want none", w.Open)
			}
		})
	}
}

// A human who names the trigger card stops it: it is the step's stop, it
// closes, and the note says it stopped though it held the trigger.
func TestAHumanReplanOfTheTriggerCardStopsIt(t *testing.T) {
	x := triggerWorld(t, "done")
	got, err := x.replan("c", factoryd.ReplanAsk{By: "ana", Comment: "too wide"})
	want := "Plan #1 goes back to the planner: 1 card stops, and its work stays on its branch. Card #2 stopped at the person's ask though " + triggerNote +
		": a person's press stays free, and the plan's revision 1 files the change its replan names."
	if err != nil || got != want {
		t.Fatalf("Replan = %q, %v; want %q", got, err, want)
	}
	if steps := x.steps("p"); !reflect.DeepEqual(steps, []plans.ReplanStep{{Origin: kernel.ReplanPerson, By: "ana", Comment: "too wide", Stops: []string{"c"}, Revision: 1}}) {
		t.Fatalf("the plan's replan steps %+v, want ana's stopping c", steps)
	}
	if state, reason := x.finalReason("c"); x.task("c").Status != "closed" || state != "closed" || reason != replanWhy {
		t.Fatalf("c %s, final %q %q; want closed with %q", x.task("c").Status, state, reason, replanWhy)
	}
}

// A person's replan of the trigger card stops it, and its session, asked
// to stop, ends with outcome replan after the plan's run took the reopen:
// the card's cut is the stop the step decided, so it closes and hands the
// plan's waits on it to the plan, and the planner waits for nothing once the card's run
// ends it.
func TestTheCutOfACardTheReplanStopsIsTakenWhileThePlanRuns(t *testing.T) {
	x := triggerWorld(t, "running")
	x.putTimeline("p", `{"step":"replan","origin":"person","by":"ana","comment":"too wide","stops":["c"],"revision":1,"time":"2026-12-24T07:12:31Z"}`+"\n")
	if got := x.child("c", "too wide"); got != (plans.ReplanChildResult{Reason: replanWhy}) {
		t.Fatalf("answer %+v, want the stop %q", got, replanWhy)
	}
	if got := x.deps("s"); !slices.Equal(got, []string{"p"}) {
		t.Fatalf("s waits on %v, want the plan in place of c", got)
	}
	if w := x.replanWait(); w.Stopped || !slices.Equal(w.Open, []string{"c"}) {
		t.Fatalf("the planner's wait %+v, want c open until its run ends it", w)
	}
	x.setStatus("c", "closed")
	if w := x.replanWait(); !w.Stopped {
		t.Fatalf("the planner waits for %v, want none", w.Open)
	}
}

// The check-in's cut of the trigger card sends the plan to its planner and
// holds the card: the step names no stop, so the planner waits for none,
// and a second cut while the plan runs gets the same hold, not a refusal
// that the plan runs.
func TestTheHeldCutOfTheTriggerCardStopsNothing(t *testing.T) {
	x := triggerWorld(t, "done")
	hold := plans.ReplanChildResult{Refused: "Plan #1 goes back to its planner for the change this card's cut names, and its next revision files it. " + triggerNote +
		", so the card is not stopped until the revision files: hold it for a person or let it run to its merge press."}
	if got := x.child("c", "split it"); got != hold {
		t.Fatalf("answer %+v, want %+v", got, hold)
	}
	want := []plans.ReplanStep{{Origin: kernel.ReplanCut, Card: "c", Work: "split it", Revision: 1}}
	if got := x.steps("p"); !reflect.DeepEqual(got, want) {
		t.Fatalf("the plan's replan steps %+v, want %+v", got, want)
	}
	if w := x.replanWait(); !w.Stopped {
		t.Fatalf("the planner waits for %v, want none", w.Open)
	}
	x.setStatus("p", "running")
	if got := x.child("c", "split it"); got != hold {
		t.Fatalf("the second cut %+v, want %+v", got, hold)
	}
	if got := x.steps("p"); len(got) != 1 {
		t.Fatalf("the plan's replan steps %+v, want the one", got)
	}
	if c := x.task("c"); c.Status != "running" {
		t.Fatalf("c %s, want running", c.Status)
	}
}
