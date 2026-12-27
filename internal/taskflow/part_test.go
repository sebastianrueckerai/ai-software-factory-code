package taskflow_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"go.temporal.io/sdk/activity"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// partRig is the run of a part's card over stubs that record their order in
// steps.
type partRig struct {
	*rig
	steps    []string
	opened   taskflow.PartOpened
	putOff   string
	backup   string
	landWhy  string
	judgeWhy string
	judgeErr error
	during   map[string]func() // run in a step
	returns  []taskflow.PartReturned
	whys     []string // what each return was asked for
}

func newPartRig(t *testing.T, change func(*partRig)) *partRig {
	t.Helper()
	p := &partRig{during: map[string]func(){}, returns: []taskflow.PartReturned{{PR: 10, Said: "The factory put 1.0 back"}}}
	p.opened = taskflow.PartOpened{PR: gateresults.PullRequest{Number: 9}}
	p.rig = newRig(t, func(h *rig) {
		h.state = activityio.RunState{Status: "queued", Source: kernel.SourcePart, Part: true}
		h.taskCfg = &activityio.TaskConfig{Session: policy.SessionCode}
	})
	if change != nil {
		change(p)
	}
	step := func(name string) {
		p.steps = append(p.steps, name)
		if f := p.during[name]; f != nil {
			f()
		}
	}
	for name, fn := range map[string]any{
		taskflow.ActivityPartOpen: func(context.Context, string) (taskflow.PartOpened, error) {
			step("open")
			return p.opened, nil
		},
		taskflow.ActivityPartPause:  func(context.Context, string) (string, error) { step("pause"); return p.putOff, nil },
		taskflow.ActivityPartBackup: func(context.Context, string) (string, error) { step("backup"); return p.backup, nil },
		taskflow.ActivityPartLand: func(context.Context, string) (taskflow.PartLanded, error) {
			step("land")
			return taskflow.PartLanded{Commit: "m1", Why: p.landWhy}, nil
		},
		taskflow.ActivityPartNodes: func(_ context.Context, _ string, l taskflow.PartLanded) (taskflow.PartLanded, error) {
			step("nodes")
			return l, nil
		},
		taskflow.ActivityPartJudge: func(context.Context, string, taskflow.PartLanded) (string, error) {
			step("judge")
			return p.judgeWhy, p.judgeErr
		},
		taskflow.ActivityPartReturn: func(_ context.Context, _, why string) (taskflow.PartReturned, error) {
			step("return")
			p.whys = append(p.whys, why)
			return p.returns[min(len(p.whys), len(p.returns))-1], nil
		},
	} {
		p.env.RegisterActivityWithOptions(fn, activity.RegisterOptions{Name: name})
	}
	return p
}

func (p *partRig) want(t *testing.T, final, reason string, drops []bool, steps ...string) {
	t.Helper()
	if got := p.run(); got != final || p.finals[0][1] != reason {
		t.Errorf("end %v, want %s: %s", p.finals, final, reason)
	}
	if !slices.Equal(p.steps, steps) || !slices.Equal(p.bumpDrops, drops) {
		t.Errorf("steps %v and drops %v, want %v and %v", p.steps, p.bumpDrops, steps, drops)
	}
	if len(p.sessions) != 0 || len(p.prsOpened) != 0 {
		t.Errorf("%d sessions and pull requests %v of the card's own, want none", len(p.sessions), p.prsOpened)
	}
}

const partDone = "the cluster runs the new versions, and its test passed"

// A move that changes no stored data pauses nothing. One that can waits for
// quiet and a backup before its merge, and the nodes' job is waited for
// before the judgment.
func TestAPartsMoveMergesAndIsJudged(t *testing.T) {
	newPartRig(t, nil).want(t, "done", partDone, nil, "open", "land", "judge")
	newPartRig(t, func(p *partRig) { p.opened.Data = true }).want(t, "done", partDone, nil, "open", "pause", "backup", "land", "judge")
	newPartRig(t, func(p *partRig) { p.opened.Nodes = true }).want(t, "done", partDone, nil, "open", "land", "nodes", "judge")
	newPartRig(t, func(p *partRig) { p.opened = taskflow.PartOpened{Current: "nothing left"} }).want(t, "done", "nothing left", nil, "open")
}

// Sessions that outlast the pause close the card with no merge. The card's
// own mark says that nothing is dropped (upkeep's BumpDrop).
func TestAPutOffMoveClosesBeforeItsMerge(t *testing.T) {
	newPartRig(t, func(p *partRig) { p.opened.Data, p.putOff = true, "Sessions still ran" }).
		want(t, "closed", "Sessions still ran", []bool{true}, "open", "pause")
}

// Only a judgment that found a fault makes the cause the move's own. Every
// other failure leaves the version to the next run, and each one returns
// what the cluster took.
func TestAFailedMoveIsReturned(t *testing.T) {
	newPartRig(t, func(p *partRig) { p.judgeWhy = "the canary did not merge" }).
		want(t, "failed", "the canary did not merge. The factory put 1.0 back", []bool{true}, "open", "land", "judge", "return")
	newPartRig(t, func(p *partRig) { p.landWhy = "not mergeable" }).
		want(t, "failed", "not mergeable. The factory put 1.0 back", []bool{false}, "open", "land", "return")
	newPartRig(t, func(p *partRig) { p.opened.Data, p.backup = true, "no space" }).
		want(t, "failed", "no space. The factory put 1.0 back", []bool{false}, "open", "pause", "backup", "return")
	newPartRig(t, func(p *partRig) { p.judgeErr = activityio.TerminalError("the store is away") }).
		want(t, "failed", "the judgment did not run: the store is away. The factory put 1.0 back", []bool{false}, "open", "land", "judge", "return")
}

// A human's close of the card before the merge ends it, and a backup that
// stands ends with it. After the merge the judgment runs to its end.
func TestACloseBeforeTheMergeEndsTheMove(t *testing.T) {
	closeIn := func(step string) func(*partRig) {
		return func(p *partRig) {
			p.opened.Data = true
			p.during[step] = func() {
				p.env.SignalWorkflow(stepnames.SignalIssueClosed, activityio.TaskSignal{Author: "sebastian"})
			}
		}
	}
	newPartRig(t, closeIn("pause")).want(t, "closed", "issue closed without merge", []bool{true}, "open", "pause")
	newPartRig(t, closeIn("backup")).want(t, "closed", "issue closed without merge", []bool{true}, "open", "pause", "backup", "return")
	newPartRig(t, closeIn("judge")).want(t, "done", partDone, nil, "open", "pause", "backup", "land", "judge")
}

// A run that starts again after the merge judges it, and does not take the
// merge as the card's end.
func TestARestartedRunJudgesAMergedMove(t *testing.T) {
	newPartRig(t, func(p *partRig) { p.state.Status, p.state.Merged, p.state.IssueClosed = "in-review", true, true }).
		want(t, "done", partDone, nil, "open", "land", "judge")
	newPartRig(t, func(p *partRig) {
		p.during["open"] = func() {
			p.env.SignalWorkflow(stepnames.SignalPRMerged, activityio.TaskSignal{Author: "sebastian", PR: 9})
		}
	}).want(t, "done", partDone, nil, "open", "land", "judge")
}

// A return that does not hold is the one case that asks a human, and the
// card does not end before the answer: Merge the revert returns the move
// again, Keep the change ends the card done.
func TestAReturnThatDoesNotHoldAsksAHuman(t *testing.T) {
	stuck := func(p *partRig) {
		p.judgeWhy = "the chain is red"
		p.returns = []taskflow.PartReturned{{PR: 10, Why: "The revert did not merge: a conflict"}, {PR: 10, Said: "The factory put 1.0 back"}}
		p.during["judge"] = func() {
			p.env.SignalWorkflow(stepnames.SignalPRMerged, activityio.TaskSignal{Author: "factory-agent", PR: 9})
			p.env.SignalWorkflow(stepnames.SignalIssueClosed, activityio.TaskSignal{Author: "factory-agent"})
		}
	}
	p := newPartRig(t, stuck)
	p.answerRevertAfter(3*time.Hour, 701, cases.ActMergeRevert)
	p.want(t, "failed", "the chain is red. The factory put 1.0 back", []bool{true}, "open", "land", "judge", "return", "return")
	if len(p.tripInputs) != 1 || p.tripInputs[0].Kind != casekinds.CaseRollRevert || p.tripInputs[0].Reason != "The move failed: the chain is red. The revert did not merge: a conflict" {
		t.Errorf("asks %+v, want one that names the failure and the return's", p.tripInputs)
	}
	p = newPartRig(t, stuck)
	p.answerRevertAfter(3*time.Hour, 701, cases.ActKeepRoll)
	p.want(t, "done", "The move failed: the chain is red. The revert did not merge: a conflict; a human kept the change, so it stays live and pull request #10 is closed", nil,
		"open", "land", "judge", "return")
	if !slices.Equal(p.kept, []int64{10}) {
		t.Errorf("closed pull requests %v, want the revert's", p.kept)
	}
}

// A step that fails for a reason of its own passes runs again.
func TestAStepOfAMoveSurvivesAFactorydThatRestarts(t *testing.T) {
	tries := 0
	p := newPartRig(t, nil)
	p.env.RegisterActivityWithOptions(func(context.Context, string) (taskflow.PartLanded, error) {
		if tries++; tries < 8 {
			return taskflow.PartLanded{}, errors.New("factoryd stopping")
		}
		return taskflow.PartLanded{Commit: "m1"}, nil
	}, activity.RegisterOptions{Name: taskflow.ActivityPartLand, DisableAlreadyRegisteredCheck: true})
	p.want(t, "done", partDone, nil, "open", "judge")
}
