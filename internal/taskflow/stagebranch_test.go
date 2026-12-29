package taskflow_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// The one ask of a stage's merge names each card of the stage, also when a gate of the merge has findings
// for the human of its own.
func TestAStagesAskNamesEachCardWhateverAsks(t *testing.T) {
	const line = "#7 Links: class prompts, paths internal/prompts/a.md"
	for name, migrations := range map[string][]string{"no finding": nil, "a finding of the migration gate": {"db/migrations/0002_x.sql"}} {
		t.Run(name, func(t *testing.T) {
			var asked []gateresults.ApprovalInput
			h := newRig(t, func(h *rig) {
				h.taskCfg = queueConfig()
				h.policyGate = gateresults.PolicyGate{Class: "prompts", Outcome: policy.OutcomeRequiresApproval, MergeRule: policy.MergeAuto, Migrations: migrations, Stage: []string{line}}
			})
			h.env.OnActivity(stepnames.ActivityRequestApproval, mock.Anything, "t1", mock.Anything).Return(func(_ context.Context, _ string, in gateresults.ApprovalInput) error {
				asked = append(asked, in)
				return nil
			})
			h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
			if final := h.run(); final != "done" {
				t.Fatalf("final = %q; want done", final)
			}
			if len(asked) != 1 {
				t.Fatalf("asks = %d, want one", len(asked))
			}
			why := asked[0].WhyHuman
			gate := slices.ContainsFunc(why, func(w string) bool { return strings.Contains(w, "schema migration, human review required") })
			if at := slices.Index(why, line); at < 0 || slices.Contains(why[at+1:], line) || gate != (migrations != nil) {
				t.Fatalf("why a human = %q, want the stage's card once, and the migration gate's finding %t", why, migrations != nil)
			}
		})
	}
}

// Migrations that merge with no human get no schema review, on a stage's branch or on main.
func TestMigrationsThatMergeWithNoHumanGetNoSchemaReview(t *testing.T) {
	for _, merge := range []bool{false, true} {
		reviews := 0
		h := newRig(t, func(h *rig) {
			h.taskCfg = queueConfig()
			h.policyGate = gateresults.PolicyGate{Class: "migration", Outcome: policy.OutcomeRequiresApproval, Migrations: []string{"db/migrations/0002_x.sql"}, MigrationsMerge: merge}
		})
		h.env.OnActivity(stepnames.ActivityGateMigration, mock.Anything, "t1", mock.Anything, mock.Anything).Return(func(context.Context, string, int64, []string) error {
			reviews++
			return nil
		})
		h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
		h.run()
		if (reviews == 0) != merge {
			t.Errorf("migrations merge %t: %d schema reviews", merge, reviews)
		}
	}
}

// The agent of a card whose turn brings in another branch than the one its pull request merges into hears
// which one conflicts.
func TestAConflictNamesTheBranchThatConflicts(t *testing.T) {
	const branch = "stage-p-r1"
	turns := 0
	h := newRig(t, func(h *rig) { h.taskCfg = queueConfig() })
	h.env.OnActivity(stepnames.ActivitySyncWithMain, mock.Anything, "t1", mock.Anything, mock.Anything).Return(func(context.Context, string, int64, string) (activityio.SyncResult, error) {
		if turns++; turns == 1 {
			return activityio.SyncResult{Conflict: "the two conflict in a.go", Branch: branch}, nil
		}
		return activityio.SyncResult{}, nil
	})
	h.signalAfter(2*time.Hour, stepnames.SignalApproved, activityio.TaskSignal{Author: "sebastian", PR: 9})
	h.run()
	if len(h.sessions) != 2 {
		t.Fatalf("sessions = %d, want one more for the conflict", len(h.sessions))
	}
	got := strings.Join(h.sessions[1].Findings, "\n")
	if !strings.Contains(got, "the branch "+branch+" no longer merges into this card's branch: the two conflict in a.go") || !strings.Contains(got, "origin/"+branch) || strings.Contains(got, "origin/"+kernel.MainBranch) {
		t.Fatalf("findings = %s, want the merge of %s", got, branch)
	}
}
