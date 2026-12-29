package gates_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// g2Green makes the checks of the card's head green.
func g2Green(r *rig) { r.fj.AddStatus(repoFull, r.head, "ci", "success") }

// g2Merge runs the Merge activity on the card's head.
func g2Merge(t *testing.T, r *rig, approver string, met ...string) (gateresults.MergeResult, error) {
	t.Helper()
	return run[gateresults.MergeResult](t, r, stepnames.ActivityMerge, r.task, r.pr, r.head, approver, "", met)
}

func g2Merged(r *rig) bool { return r.fj.Issue(repoFull, r.pr).Pull.Merged }

// g2OpenApproval opens the card's merge approval request.
func g2OpenApproval(t *testing.T, r *rig) {
	t.Helper()
	if _, err := r.pg.OpenApproval(t.Context(), kernel.ApprovalRequest{Kind: "merge", TaskID: r.task, PRNumber: r.pr}); err != nil {
		t.Fatal(err)
	}
}

func g2Approval(t *testing.T, r *rig) kernel.ApprovalRequest {
	t.Helper()
	a, ok, err := r.pg.NewestApproval(t.Context(), r.task, "merge")
	if err != nil || !ok {
		t.Fatalf("approval = %+v, %v, %v", a, ok, err)
	}
	return a
}

func TestAMergeRefusedOnAMovedHeadVoidsTheApproval(t *testing.T) {
	r := newRig(t, nil)
	g2Green(r)
	g2OpenApproval(t, r)
	moved := r.fj.Commit(repoFull, "card", "the agent pushes again", map[string]string{"y.go": "package y\n"})
	res, err := g2Merge(t, r, "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if res.Merged || res.Conflict || res.RedHead || !res.MovedHead || !strings.Contains(res.Refusal, moved) {
		t.Fatalf("result = %+v, want a moved-head refusal naming %s", res, moved)
	}
	if got := r.comments(); len(got) != 1 || !strings.Contains(got[0], moved) {
		t.Fatalf("comments %q", got)
	}
	a := g2Approval(t, r)
	if a.Status != kernel.RequestSuperseded || a.DecidedBy != kernel.FactoryDecider || !strings.Contains(a.DecisionNote, "moved to "+moved) {
		t.Fatalf("approval = %+v, want the granted approval voided by the factory", a)
	}
	r.timelineStep("merge_moved_head")
}

func TestAMergeRefusesAHeadWhoseChecksAreNotGreen(t *testing.T) {
	for status, state := range map[string]string{"failure": "failure", "pending": "pending", "none": ""} {
		t.Run(status, func(t *testing.T) {
			r := newRig(t, nil)
			if status != "none" {
				r.fj.AddStatus(repoFull, r.head, "ci", status)
			}
			g2OpenApproval(t, r)
			from := time.Now()
			res, err := g2Merge(t, r, "sebastian")
			if err != nil {
				t.Fatal(err)
			}
			line := "the checks are red on " + r.head + ": the merge waits for a green head"
			if res != (gateresults.MergeResult{Refusal: line, RedHead: true}) || g2Merged(r) {
				t.Fatalf("result %+v, merged %v; want the red head refused before any merge", res, g2Merged(r))
			}
			if a := g2Approval(t, r); a.Status != "pending" || a.DecisionNote != line {
				t.Fatalf("approval = %+v, want pending with the card line", a)
			}
			if got := r.comments(); !slices.Equal(got, []string{"The checks are red on " + r.head + ": the merge waits for a green head."}) {
				t.Fatalf("comments = %q", got)
			}
			step := r.timelineStep("merge_red_head")
			if step["commit"] != r.head || step["approver"] != "sebastian" || step["state"] != state {
				t.Fatalf("merge_red_head step = %v", step)
			}
			got, _, err := r.pg.Task(t.Context(), r.task)
			if err != nil || got.Gate != gateresults.GateApproval || got.GateSince.Before(from) {
				t.Fatalf("the card is in %q since %v (%v), want the approval gate since the refusal", got.Gate, got.GateSince, err)
			}
		})
	}
}

// A revert card merges only under the pause that names it, a plan's: one
// that outlived its pause would revert commits on a main that went on.
func TestARevertCardMergesOnlyUnderThePauseThatNamesIt(t *testing.T) {
	for _, tc := range []struct {
		name    string
		paused  bool
		refusal string
	}{
		{"its plan's pause stands", true, ""},
		{"the pause ended", false, "no pause of the merge queue names this revert: the plan's revert ended without it"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, nil)
			g2Green(r)
			r.card(func(c *kernel.Task) { c.Source = kernel.SourceRevert })
			if tc.paused {
				p := cases.QueuePause{Project: repoFull, Since: time.Now().Add(-time.Hour), Plan: "t-plan", RevertTask: r.task}
				if ok, err := r.pg.PauseQueueForRevert(t.Context(), p); err != nil || !ok {
					t.Fatalf("pause = %v, %v", ok, err)
				}
			}
			res, err := g2Merge(t, r, "sebastian")
			if err != nil {
				t.Fatal(err)
			}
			if tc.refusal == "" {
				if !res.Merged || !g2Merged(r) {
					t.Fatalf("result %+v; want the revert merged", res)
				}
				return
			}
			if res.Merged || g2Merged(r) || !strings.Contains(res.Refusal, tc.refusal) {
				t.Fatalf("result %+v, merged %v; want a refusal naming %q and no merge", res, g2Merged(r), tc.refusal)
			}
		})
	}
}

// The pause of the merge queue holds the merge itself, of a card that already
// has its turn and of a roll, which waits in no queue. The card that repairs
// main merges under it, as does the canary, which proves the cluster, and the held
// one once the pause ended.
func TestARedMainHoldsEveryMergeButItsRepair(t *testing.T) {
	for name, tc := range map[string]struct {
		source string
		card   string // the pause's card: none, another card or the merging one
		plan   string
		want   string
	}{
		"a card at its turn, while the red jobs run again": {source: kernel.SourceWebhook, want: "waits on main, which is red: the factory is on it"},
		"a card at its turn, after the pause's card ended": {source: kernel.SourceWebhook, card: "t-ended", want: "waits on main, which is red: the factory is on it"},
		"a card at its turn, while a card repairs main":    {source: kernel.SourceWebhook, card: "t-fix", want: "waits on main, which is red: card #40 is on it"},
		"a roll": {source: kernel.SourceRoll, card: "t-fix", want: "waits on main, which is red: card #40 is on it"},
		"a card at its turn, while a plan's work comes off main": {source: kernel.SourceWebhook, plan: "t-fix", want: "waits on main: the work of plan #40 comes off it"},
		"the card that repairs main":                             {source: kernel.SourceMainFix, card: "own"},
		"a repair card the pause does not name yet":              {source: kernel.SourceMainFix},
		"the canary, which proves a part's move":                 {source: kernel.SourceCanary, card: "t-fix"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, nil)
			g2Green(r)
			r.card(func(c *kernel.Task) { c.Source = tc.source })
			if err := r.pg.CreateTask(t.Context(), kernel.Task{ID: "t-fix", Kind: "agent", Status: "running", Objective: "fix main", Repository: repoFull, Source: kernel.SourceMainFix, Track: "direct", IssueNumber: 40}); err != nil {
				t.Fatal(err)
			}
			if err := r.pg.CreateTask(t.Context(), kernel.Task{ID: "t-ended", Kind: "human", Status: "closed", Objective: "main stays red", Repository: repoFull, Source: kernel.SourceStillRed, Track: "direct", IssueNumber: 41}); err != nil {
				t.Fatal(err)
			}
			if tc.card == "own" {
				tc.card = r.task
			}
			p := cases.QueuePause{Project: repoFull, RunID: 7, SHA: "bad", Since: time.Now(), FixTask: tc.card, Plan: tc.plan}
			pause := r.pg.PauseQueue
			if tc.plan != "" {
				pause = r.pg.PauseQueueForRevert
			}
			if ok, err := pause(t.Context(), p); err != nil || !ok {
				t.Fatalf("pause = %v, %v", ok, err)
			}
			res, err := g2Merge(t, r, "sebastian")
			if err != nil || res.Paused != tc.want || res.Merged != (tc.want == "") || g2Merged(r) != (tc.want == "") {
				t.Fatalf("the merge under the pause = %+v, %v; want it held for %q", res, err, tc.want)
			}
			if err := r.pg.ClearQueuePause(t.Context(), repoFull); err != nil {
				t.Fatal(err)
			}
			if res, err = g2Merge(t, r, "sebastian"); err != nil || !res.Merged {
				t.Fatalf("the merge after the pause = %+v, %v; want it merged", res, err)
			}
		})
	}
}

// The cheap turn's checked head holds for the synced head alone: a push past the synced head
// leaves the merge of the synced head on the checked head's green refused as moved, and the
// pushed change, which no check judged, is not merged.
func TestACheckedHeadsGreenMergesNoHeadPushedAfterIt(t *testing.T) {
	r := newRig(t, nil)
	g2Green(r)
	synced := r.fj.Commit(repoFull, "card", "Merge main into the card", map[string]string{"z.go": "package z\n"})
	pushed := r.fj.Commit(repoFull, "card", "the agent pushes again", map[string]string{"y.go": "package y\n"})
	g2OpenApproval(t, r)
	res, err := run[gateresults.MergeResult](t, r, stepnames.ActivityMerge, r.task, r.pr, synced, "sebastian", r.head, []string(nil))
	if err != nil {
		t.Fatal(err)
	}
	if res.Merged || !res.MovedHead || !strings.Contains(res.Refusal, pushed) || g2Merged(r) {
		t.Fatalf("result = %+v, merged %v; want a moved-head refusal naming %s", res, g2Merged(r), pushed)
	}
}

// A card on hold does not merge: the merge answers the hold and the card goes
// back to the queue, also when the hold came after its turn.
func TestAHeldCardDoesNotMerge(t *testing.T) {
	r := newRig(t, nil)
	g2Green(r)
	exec(t, r.pg, `UPDATE tasks SET hold_at = now(), hold_by = 'factoryd', hold_reason = 'its work came off main' WHERE id = $1`, r.task)
	res, err := g2Merge(t, r, "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := r.pg.Task(t.Context(), r.task)
	if res != (gateresults.MergeResult{Paused: "on hold: its work came off main"}) || g2Merged(r) || err != nil || got.Gate != gateresults.GateMergeQueue {
		t.Fatalf("result %+v, merged %v, gate %q (%v); want the hold's wait in the queue", res, g2Merged(r), got.Gate, err)
	}
}
