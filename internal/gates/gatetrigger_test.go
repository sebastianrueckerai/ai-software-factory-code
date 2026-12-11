package gates_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// g6triggerRig is the rig of a done plan with its integration card t1 in
// review: the shape a replan of the card meets.
func g6triggerRig(t *testing.T) *gateRig {
	t.Helper()
	g := newGateRig(t, gateRigCriteria(testCriterion("c1")))
	wf := &g6Workflows{}
	g.cfg.Workflows = wf
	g.build()
	g.pg.DB()
	exec(t, g.pg, `UPDATE tasks SET status = 'done', finished_at = now(), issue_number = $2 WHERE id = $1`, gateRigPlan, g.pr)
	if err := g.objects.Put(t.Context(), "sessions/"+gateRigPlan+"/timeline.jsonl", nil); err != nil {
		t.Fatal(err)
	}
	return g
}

// g6replan asks the replan of card t1 with work.
func g6replan(t *testing.T, g *gateRig) factoryd.ReplanChildResult {
	t.Helper()
	res, err := run[factoryd.ReplanChildResult](t, g.rig, factoryd.ActivityReplanChild, "t1", "different work")
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// The integration card's open pull request is the plan's criteria-gate
// trigger: its replan is refused until the plan's replan completes with a
// filed revision, because the stop would drop the pull request the gate's
// merge press runs on.
func TestG6TheCriteriaGateTriggerIsSparedFromAReplan(t *testing.T) {
	g := g6triggerRig(t)
	res := g6replan(t, g)
	if res.Refused == "" || res.Reason != "" {
		t.Fatalf("replan = %+v, want a refusal", res)
	}
	for _, line := range strings.Split(strings.TrimSpace(g.timeline()), "\n") {
		var m map[string]any
		if err := jsonUnmarshal(line, &m); err == nil && m["step"] == "replan_stop" {
			t.Fatalf("the card holds a replan_stop: %v", m)
		}
	}
}

// A card whose pull request is merged, that names no pull request, that is
// no integration card, or whose plan's criteria all stand met, is no
// trigger: its replan stops it for the plan's planner.
func TestG6ACardThatIsNoGateTriggerStopsForItsReplan(t *testing.T) {
	for name, change := range map[string]func(*gateRig){
		"merged pull request": func(g *gateRig) { g.fj.Close(repoFull, g.pr, g.fj.BotUser) },
		"no pull request":     func(g *gateRig) { exec(t, g.pg, `UPDATE tasks SET pr_number = 0 WHERE id = 't1'`) },
		"a feature card":      func(g *gateRig) { g.card("sizes", "in-review") },
		"a delta card of a plan with no integration card": func(g *gateRig) {
			g.card("delta-2", "in-review")
		},
		"settled criteria": func(g *gateRig) {
			if err := g.pg.PutGateVerdicts(t.Context(), "t1", "t1", factoryd.CriteriaSourceApprover,
				[]factoryd.CriterionVerdict{{Criterion: "c1", Verdict: "met", Kind: factoryd.CriterionTest, DecidedBy: "sebastian"}}, nil); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			g := g6triggerRig(t)
			change(g)
			res := g6replan(t, g)
			if res.Refused != "" || res.Reason == "" {
				t.Fatalf("replan = %+v, want the card stopped", res)
			}
			g.timelineStep("replan_stop")
		})
	}
}

// A card off any plan cannot be replanned.

// A forge read failure preserves the fail direction at the replan: the
// refusal names the pull request, the card is not stopped.
