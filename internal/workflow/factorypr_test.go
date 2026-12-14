package workflow_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func factoryPRCard(h *rig, st factoryd.RunState) {
	st.FactoryPR, st.PR, st.Head = true, factoryd.PullRequest{Number: 9, URL: "https://git.example/sf/r/pulls/9"}, "c7"
	if st.Source == "" {
		st.Source = factoryd.SourceTemplateUpdate
	}
	h.state = st
}

type approval struct {
	commit             string
	redChecks, factory bool
	why                []string
}

// approvals records the merge asks and answers the head checks in turn, the last repeating.
func approvals(h *rig, head ...factoryd.ChecksResult) *[]approval {
	var asked []approval
	h.env.OnActivity(factoryd.ActivityRequestApproval, mock.Anything, mock.Anything, mock.Anything).Return(
		func(_ context.Context, _ string, in factoryd.ApprovalInput) error {
			asked = append(asked, approval{in.Commit, in.RedChecks, in.Factory, in.WhyHuman})
			return nil
		})
	n := 0
	h.env.OnActivity(factoryd.ActivityHeadChecks, mock.Anything, mock.Anything, mock.Anything).Return(
		func(context.Context, string, string) (factoryd.ChecksResult, error) {
			n++
			return head[min(n, len(head))-1], nil
		})
	return &asked
}

// A card of a pull request the factory opened runs that pull request through
// the gates from running to review and starts no session, writes no branch and
// opens no pull request, whether it starts queued or the heal restarts it
// while it waits; one with no pull request linked fails at once.
func TestAFactoryPullRequestCardRunsItsGatesAndNoSession(t *testing.T) {
	for name, st := range map[string]factoryd.RunState{
		"queued":          {Status: "queued", Source: factoryd.SourceSchemaCopy},
		"github sync":     {Status: "queued", Source: factoryd.SourceGitHubSync},
		"waiting human":   {Status: "waiting-human", Source: factoryd.SourceSchemaCopy, Question: "the review's supervisor asks whether the copy may merge"},
		"waiting poster":  {Status: "waiting-poster", Source: factoryd.SourceSchemaCopy, InfoRequest: 651, InfoAnswered: true},
		"template update": {Status: "queued", Source: factoryd.SourceTemplateUpdate},
	} {
		t.Run(name, func(t *testing.T) {
			h := newRig(t, func(h *rig) { factoryPRCard(h, st) })
			h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
			if final := h.run(); final != "done" {
				t.Fatalf("final = %q, finals %v", final, h.finals)
			}
			if !slices.Equal(h.states, []string{"running", "in-review"}) || len(h.sessions) != 0 || h.rollCuts != 0 || len(h.prsOpened) != 0 {
				t.Fatalf("states %v, sessions %d, roll cuts %d, pull requests opened %v: want the gates from running and no work", h.states, len(h.sessions), h.rollCuts, h.prsOpened)
			}
			if !slices.Equal(h.checksRead, []string{"c7"}) || !slices.Equal(h.merges, []string{"9 c7 sebastian"}) {
				t.Fatalf("checks read %v, merges %v: want the adopted head's checks and its approved merge", h.checksRead, h.merges)
			}
		})
	}
	h := newRig(t, func(h *rig) {
		h.state = factoryd.RunState{Status: "queued", FactoryPR: true, Source: factoryd.SourceSchemaCopy}
	})
	if final := h.run(); final != "failed" || h.finals[0][1] != "factory pull request: none is linked to the card" || len(h.states) != 0 || len(h.sessions) != 0 {
		t.Fatalf("final %q, finals %v, states %v: want a failed card at once", final, h.finals, h.states)
	}
}

// A factory pull request card has no agent: red checks and the review's
// concerns go to a human's approval that names each, a pending head is waited
// out and asked on its conclusion, a re-run asks again on the new head, and a
// change request closes the card with the reviewer's words.
func TestAFactoryPullRequestCardTakesItsFindingsToAHuman(t *testing.T) {
	red := `check "pr / check (pull_request)": failure`
	concern := "ci.yml: the smoke job has no trigger"
	redCheck := factoryd.ChecksResult{State: factoryd.ChecksFailure, Findings: []string{red}}
	green := factoryd.ChecksResult{State: factoryd.ChecksSuccess}
	pending := factoryd.ChecksResult{State: factoryd.ChecksPending, Findings: []string{"no check has reported on c7 yet"}}
	approve := func(h *rig) {
		h.signalAfter(time.Hour, factoryd.SignalRerunChecks, factoryd.TaskSignal{Author: "anna", PR: 9})
		h.signalAfter(2*time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
	}

	t.Run("findings", func(t *testing.T) {
		var asked *[]approval
		h := newRig(t, func(h *rig) {
			factoryPRCard(h, factoryd.RunState{Status: "queued"})
			h.checksResults = []factoryd.ChecksResult{redCheck}
			h.reviewResults = []factoryd.Review{{Verdict: "concerns", Summary: "the smoke job never runs", Findings: []string{concern}}}
		})
		asked = approvals(h, redCheck)
		h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
		if final := h.run(); final != "done" || len(h.sessions) != 0 {
			t.Fatalf("final %q, sessions %d, finals %v", final, len(h.sessions), h.finals)
		}
		if len(*asked) != 1 || len((*asked)[0].why) != 3 || !strings.Contains((*asked)[0].why[0], "no agent works on it") ||
			(*asked)[0].why[1] != "checks, round 1: "+red || (*asked)[0].why[2] != "review, round 1: "+concern {
			t.Fatalf("approvals %+v, want one whose card names the missing agent, the red check and the concern", *asked)
		}
	})

	t.Run("rerun", func(t *testing.T) {
		h := newRig(t, func(h *rig) {
			factoryPRCard(h, factoryd.RunState{Status: "queued"})
			h.checksResults = []factoryd.ChecksResult{redCheck, green}
		})
		asked := approvals(h, redCheck, green)
		approve(h)
		if final := h.run(); final != "done" {
			t.Fatalf("final %q, finals %v", final, h.finals)
		}
		if got := *asked; len(got) != 2 || got[0].commit != "c7" || !got[0].redChecks || !got[0].factory ||
			got[1].commit != "c2" || got[1].redChecks || !got[1].factory {
			t.Fatalf("approvals %+v: want c7's on red checks, then the re-run head's on green", got)
		}
		if !slices.Equal(h.reruns, []string{"c7"}) || !slices.Equal(h.merges, []string{"9 c2 sebastian"}) || len(h.sessions) != 0 {
			t.Fatalf("re-runs %v, merges %v: want c7 run again once and the new head merged", h.reruns, h.merges)
		}
	})

	t.Run("pending head", func(t *testing.T) {
		h := newRig(t, func(h *rig) { factoryPRCard(h, factoryd.RunState{Status: "queued"}) })
		asked := approvals(h, pending, green)
		h.signalAfter(time.Hour, factoryd.SignalApproved, factoryd.TaskSignal{Author: "sebastian", PR: 9})
		if final := h.run(); final != "done" {
			t.Fatalf("final %q, finals %v", final, h.finals)
		}
		if got := *asked; len(got) != 1 || got[0].commit != "c7" || got[0].redChecks || !got[0].factory {
			t.Fatalf("approvals %+v: want one factory ask on c7 that says nothing of red checks", got)
		}
	})

	t.Run("pending head turns red", func(t *testing.T) {
		h := newRig(t, func(h *rig) {
			factoryPRCard(h, factoryd.RunState{Status: "queued"})
			h.checksResults = []factoryd.ChecksResult{green, redCheck, green}
		})
		asked := approvals(h, pending, green)
		approve(h)
		if final := h.run(); final != "done" {
			t.Fatalf("final %q, finals %v", final, h.finals)
		}
		if got := *asked; len(got) != 2 || !got[0].redChecks || got[1].redChecks || got[1].commit != "c2" {
			t.Fatalf("approvals %+v: want the wait's red conclusion, then the re-run head's green", got)
		}
	})

	t.Run("change request", func(t *testing.T) {
		h := newRig(t, func(h *rig) { factoryPRCard(h, factoryd.RunState{Status: "queued", Source: factoryd.SourceSchemaCopy}) })
		asked := approvals(h, green)
		h.signalAfter(time.Hour, factoryd.SignalChangesRequested, factoryd.TaskSignal{Author: "anna", PR: 9, Body: "the copy is of the wrong build"})
		if final := h.run(); final != "closed" || !strings.HasSuffix(h.finals[0][1], ": reviewer anna requested changes: the copy is of the wrong build") {
			t.Fatalf("final %q, finals %v", final, h.finals)
		}
		if len(*asked) != 1 || len(h.merges) != 0 || len(h.sessions) != 0 {
			t.Fatalf("approvals %+v, merges %v: want one ask and no merge", *asked, h.merges)
		}
	})
}

// Reconcile of a card of a pull request the factory opened takes the pull
// request from the number on the row, whatever branch it stands on: open, it
// is adopted at its head; merged, the card is told so; with no number it
// adopts no branch's pull request.
func TestAFactoryPullRequestCardIsAdoptedFromItsRowsNumber(t *testing.T) {
	g := newCardWorld(t, func(task *kernel.Task) { task.Status, task.Source = "queued", factoryd.SourceSchemaCopy })
	sha := g.fj.Commit("sf/app", "factory/schema-abc", "the copy", map[string]string{"schemas/a.sql": "select 1;\n"})
	pr := g.fj.AddPull("sf/app", "", "factory/schema-abc", "main", g.fj.BotUser, "Copy the schemas")
	read := func() factoryd.RunState {
		var st factoryd.RunState
		actOut(t, g.actEnv(), factoryd.ActivityReconcile, &st, cardID)
		return st
	}
	if st := read(); !st.FactoryPR || st.PR.Number != 0 || st.Head != "" {
		t.Fatalf("RunState = %+v, want a factory card with no pull request adopted: its row holds no number", st)
	}
	mustExec(t, g.pg, `UPDATE tasks SET pr_number = $2 WHERE id = $1`, cardID, pr.Number)
	if st := read(); !st.FactoryPR || st.PR.Number != pr.Number || st.Head != sha || st.Merged || st.PRClosed {
		t.Fatalf("RunState = %+v, want pull request #%d adopted at %s", st, pr.Number, sha)
	}
	pr.Pull.Merged = true
	pr.State = "closed"
	if st := read(); !st.Merged {
		t.Fatalf("RunState = %+v, want the merged pull request reported merged", st)
	}
}

// A card on the human lane has no run: Reconcile marks it to skip, so no
// session starts whatever is said on its issue.
func TestAHumanCardRunsNoSession(t *testing.T) {
	g := newCardWorld(t, func(task *kernel.Task) { task.Kind = "human" })
	var st factoryd.RunState
	actOut(t, g.actEnv(), factoryd.ActivityReconcile, &st, cardID)
	if !st.Skip {
		t.Fatalf("RunState = %+v, want the human card skipped", st)
	}
}
