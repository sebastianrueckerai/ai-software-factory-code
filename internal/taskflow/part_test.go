package taskflow_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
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
	nodesWhy string
	judgeWhy string
	ended    taskflow.PartEnded
	judgeErr error
	during   map[string]func() // run in a step
	returns  []taskflow.PartReturned
	faults   []taskflow.PartFault // what each return was asked for
	landings []taskflow.PartLanded
	landErr  error
	again    bool
}

func newPartRig(t *testing.T, change func(*partRig)) *partRig {
	t.Helper()
	p := &partRig{during: map[string]func(){}, returns: []taskflow.PartReturned{{PR: 10, Took: true, Said: "The factory put 1.0 back"}}}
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
			if p.landWhy != "" || p.landErr != nil {
				return taskflow.PartLanded{Why: p.landWhy}, p.landErr
			}
			return taskflow.PartLanded{Commit: "m1"}, nil
		},
		taskflow.ActivityPartNodes: func(_ context.Context, _ string, l taskflow.PartLanded) (taskflow.PartLanded, error) {
			step("nodes")
			l.Why, l.Again = p.nodesWhy, p.again
			return l, nil
		},
		taskflow.ActivityPartJudge: func(context.Context, string, taskflow.PartLanded) (taskflow.PartFault, error) {
			step("judge")
			return taskflow.PartFault{Why: p.judgeWhy, Again: p.again}, p.judgeErr
		},
		taskflow.ActivityPartReturn: func(_ context.Context, _ string, l taskflow.PartLanded, f taskflow.PartFault) (taskflow.PartReturned, error) {
			step("return")
			p.faults, p.landings = append(p.faults, f), append(p.landings, l)
			return p.returns[min(len(p.faults), len(p.returns))-1], nil
		},
		taskflow.ActivityPartEnd: func(context.Context, string) (taskflow.PartEnded, error) { step("end"); return p.ended, nil },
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

// A move that changes no stored data and restarts no node pauses nothing. The
// other two wait for quiet before the merge. A move of stored data makes a
// backup too and tells the guard its end. For a move of the nodes their job is
// waited for before the judgment.
func TestAPartsMoveMergesAndIsJudged(t *testing.T) {
	newPartRig(t, nil).want(t, "done", partDone, nil, "open", "land", "judge")
	newPartRig(t, func(p *partRig) { p.opened.Data = true }).want(t, "done", partDone, nil, "open", "pause", "backup", "land", "judge", "end")
	newPartRig(t, func(p *partRig) { p.opened.Nodes = true }).want(t, "done", partDone, nil, "open", "pause", "land", "nodes", "judge")
	newPartRig(t, func(p *partRig) { p.opened = taskflow.PartOpened{Current: "nothing left"} }).want(t, "done", "nothing left", nil, "open")
}

// Sessions that outlast the pause close the card with no merge. The card's
// own mark says that nothing is dropped (upkeep's BumpDrop).
func TestAPutOffMoveClosesBeforeItsMerge(t *testing.T) {
	newPartRig(t, func(p *partRig) { p.opened.Data, p.putOff = true, "Sessions still ran" }).
		want(t, "closed", "Sessions still ran", []bool{true}, "open", "pause", "end")
}

// Every failure after the merge is the move's own and returns it, a test
// that broke off too: the broken part may be what the test reads. Only a
// fault that says so leaves the version to the next run. A move that did not
// merge has nothing to return and drops nothing.
func TestAFailedMoveIsReturned(t *testing.T) {
	newPartRig(t, func(p *partRig) { p.judgeWhy = "the canary did not merge" }).
		want(t, "failed", "the canary did not merge. The factory put 1.0 back", []bool{true}, "open", "land", "judge", "return")
	newPartRig(t, func(p *partRig) { p.landWhy = "not mergeable" }).
		want(t, "failed", "not mergeable", []bool{false}, "open", "land")
	newPartRig(t, func(p *partRig) { p.opened.Data, p.backup = true, "no space" }).
		want(t, "failed", "no space", []bool{false}, "open", "pause", "backup", "end")
	newPartRig(t, func(p *partRig) { p.judgeErr = activityio.TerminalError("the store is away") }).
		want(t, "failed", "the test of the cluster did not run: the store is away. The factory put 1.0 back", []bool{true}, "open", "land", "judge", "return")
	newPartRig(t, func(p *partRig) { p.judgeWhy, p.again = "a session died", true }).
		want(t, "failed", "a session died. The factory put 1.0 back", []bool{false}, "open", "land", "judge", "return")
	// the merge step broke off after its merge: the return finds what the
	// cluster took
	newPartRig(t, func(p *partRig) { p.landErr = activityio.TerminalError("Forgejo is away") }).
		want(t, "failed", "the merge did not run: Forgejo is away. The factory put 1.0 back", []bool{true}, "open", "land", "return")
	newPartRig(t, func(p *partRig) {
		p.landErr, p.returns = activityio.TerminalError("Forgejo is away"), []taskflow.PartReturned{{Said: "Nothing merged"}}
	}).want(t, "failed", "the merge did not run: Forgejo is away. Nothing merged", []bool{false}, "open", "land", "return")
	p := newPartRig(t, func(p *partRig) { p.judgeWhy = "the chain is red" })
	p.run()
	if len(p.landings) != 1 || p.landings[0].Commit != "m1" {
		t.Errorf("the return was asked with %+v, want the merge commit m1", p.landings)
	}
}

// Checks run before the pause. Red ones run once more; red again, the move
// is their cause and its version drops, unless they are red on main too.
// Neither pauses the factory.
func TestRedChecksEndADataMoveBeforeThePause(t *testing.T) {
	red := func(onMain bool) activityio.ChecksResult {
		return activityio.ChecksResult{State: activityio.ChecksFailure, Failed: []activityio.FailedCheck{{Name: "validate", OnMain: onMain}}}
	}
	green := activityio.ChecksResult{State: activityio.ChecksSuccess}
	for name, tc := range map[string]struct {
		checks        []activityio.ChecksResult
		final, reason string
		drops         []bool
		steps         []string
	}{
		"red twice":                            {[]activityio.ChecksResult{red(false), red(false)}, "failed", `the checks "validate" fail on the move`, []bool{true}, []string{"open", "end"}},
		"red on main too":                      {[]activityio.ChecksResult{red(true), red(true)}, "failed", `the checks "validate" (it fails on main too) fail on main too, so the move is not their cause. The update's next run tries the move again`, []bool{false}, []string{"open", "end"}},
		"green on the second run":              {[]activityio.ChecksResult{red(false), green}, "done", partDone, nil, []string{"open", "pause", "backup", "land", "judge", "end"}},
		"held back by a pause, then red twice": {[]activityio.ChecksResult{{State: activityio.ChecksHeld}, red(false), {State: activityio.ChecksHeld}, red(false)}, "failed", `the checks "validate" fail on the move`, []bool{true}, []string{"open", "end"}},
		"no check on pull requests":            {[]activityio.ChecksResult{{State: activityio.ChecksNoRun}}, "done", partDone, nil, []string{"open", "pause", "backup", "land", "judge", "end"}},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPartRig(t, func(p *partRig) { p.opened.Data, p.checksResults = true, tc.checks })
			p.want(t, tc.final, tc.reason, tc.drops, tc.steps...)
			if len(p.checksRead) != len(tc.checks) {
				t.Errorf("%d reads of the checks, want %d", len(p.checksRead), len(tc.checks))
			}
		})
	}
}

// A close by a human ends the wait for quiet at once, not when the sessions
// drain.
func TestACloseEndsThePauseAtOnce(t *testing.T) {
	p := newPartRig(t, func(p *partRig) { p.opened.Data = true })
	p.env.RegisterActivityWithOptions(func(ctx context.Context, _ string) (string, error) {
		p.env.SignalWorkflow(stepnames.SignalIssueClosed, activityio.TaskSignal{Author: "sebastian"})
		for ctx.Err() == nil { // sessions run on until the cancel
			activity.RecordHeartbeat(ctx)
			time.Sleep(time.Millisecond)
		}
		return "", ctx.Err()
	}, activity.RegisterOptions{Name: taskflow.ActivityPartPause, DisableAlreadyRegisteredCheck: true})
	p.want(t, "closed", "issue closed without merge", []bool{true}, "open", "end")
}

// While a return of a data move does not hold, the question says that the
// pause stands.
func TestAStuckDataMoveSaysThatThePauseStands(t *testing.T) {
	p := newPartRig(t, func(p *partRig) {
		p.opened.Data, p.judgeWhy = true, "the chain is red"
		p.returns = []taskflow.PartReturned{{Took: true, Why: "The restore of the part's data failed: no space left"}}
	})
	p.answerRevertAfter(3*time.Hour, 701, cases.ActKeepRoll)
	const asked = "The move failed: the chain is red. The restore of the part's data failed: no space left. The whole factory waits for your answer: no session, check or merge starts, since a later restore would undo new work. Choose “Merge the revert” to try the return again, or “Keep the change” to keep the new version"
	p.want(t, "done", asked+"; a human kept the change, so it stays live", nil, "open", "pause", "backup", "land", "judge", "return", "end")
	if len(p.tripInputs) != 1 || p.tripInputs[0].Reason != asked {
		t.Errorf("asks %+v, want %q", p.tripInputs, asked)
	}
}

// A failed move of the nodes ends its pause after its return, once the job works
// on no node. A job that gave up drops no version. A node that the job still
// works on is a question for a human.
func TestAFailedMoveOfTheNodesEndsItsPauseAfterTheReturn(t *testing.T) {
	steps := []string{"open", "pause", "land", "nodes", "return", "end"}
	newPartRig(t, func(p *partRig) { p.opened.Nodes, p.nodesWhy, p.ended.Runs = true, "a node failed", "No node runs 1.1" }).
		want(t, "failed", "a node failed. The factory put 1.0 back. No node runs 1.1", []bool{true}, steps...)
	newPartRig(t, func(p *partRig) { p.opened.Nodes, p.nodesWhy, p.again = true, "the job gave up", true }).
		want(t, "failed", "the job gave up. The factory put 1.0 back", []bool{false}, steps...)
	p := newPartRig(t, func(p *partRig) {
		p.opened.Nodes, p.nodesWhy, p.ended = true, "a node failed", taskflow.PartEnded{Runs: "These nodes run 1.1: sf-1", Why: "The job works on the node sf-2"}
	})
	p.answerRevertAfter(3*time.Hour, 701, cases.ActKeepRoll)
	const asked = "The move failed: a node failed. The factory put 1.0 back. These nodes run 1.1: sf-1. The job works on the node sf-2"
	p.want(t, "done", asked+"; a human kept the change, so it stays live and pull request #10 is closed", nil, steps...)
	if len(p.tripInputs) != 1 || p.tripInputs[0].Reason != asked {
		t.Errorf("asks %+v, want %q", p.tripInputs, asked)
	}
}

// The pause of a move of the nodes ends with its judgment and its return: when a
// human must decide, the factory works on, and the question names no pause.
func TestAStuckMoveOfTheNodesLiftsThePause(t *testing.T) {
	p := newPartRig(t, func(p *partRig) {
		p.opened.Nodes, p.judgeWhy = true, "the chain is red"
		p.returns = []taskflow.PartReturned{{PR: 10, Took: true, Why: "The revert did not merge: a conflict"}}
	})
	p.answerRevertAfter(3*time.Hour, 701, cases.ActKeepRoll)
	const asked = "The move failed: the chain is red. The revert did not merge: a conflict"
	p.want(t, "done", asked+"; a human kept the change, so it stays live and pull request #10 is closed", nil, "open", "pause", "land", "nodes", "judge", "return", "end")
	if len(p.tripInputs) != 1 || p.tripInputs[0].Reason != asked {
		t.Errorf("asks %+v, want %q", p.tripInputs, asked)
	}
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
	newPartRig(t, closeIn("pause")).want(t, "closed", "issue closed without merge", []bool{true}, "open", "pause", "end")
	newPartRig(t, closeIn("backup")).want(t, "closed", "issue closed without merge", []bool{true}, "open", "pause", "backup", "end")
	newPartRig(t, closeIn("judge")).want(t, "done", partDone, nil, "open", "pause", "backup", "land", "judge", "end")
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

// Every step of a part's move, its return among them, waits through 6 minutes
// without Forgejo.
func TestAPartsReturnSurvivesSixMinutesWithoutForgejo(t *testing.T) {
	p := newPartRig(t, func(p *partRig) { p.judgeWhy = "the chain is red" })
	g := &gone{h: p.rig, d: 6 * time.Minute}
	p.env.OnActivity(taskflow.ActivityPartReturn, mock.Anything, "t1", mock.Anything, mock.Anything).Return(
		func(context.Context, string, taskflow.PartLanded, taskflow.PartFault) (taskflow.PartReturned, error) {
			return taskflow.PartReturned{PR: 10, Took: true, Said: "The factory put 1.0 back"}, g.err()
		})
	if final := p.run(); final != "failed" || len(p.asks) != 0 || p.finals[0][1] != "the chain is red. The factory put 1.0 back" {
		t.Fatalf("final = %q, asks %q, reason %q after %d tries; want the return and no ask", final, p.asks, p.finals[0][1], g.tries)
	}
}
