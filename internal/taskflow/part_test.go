package taskflow_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/mock"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/workflow"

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
	idleErr  error
	judgeWhy string
	ends     []taskflow.PartEnded // the last one stays
	idled    taskflow.PartIdled
	judgeErr error
	during   map[string]func() // run in a step
	returns  []taskflow.PartReturned
	faults   []taskflow.PartFault // what each return was asked for
	landings []taskflow.PartLanded
	landErr  error
	backErrs []error // of the first returns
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
			if len(p.backErrs) >= len(p.faults) {
				return taskflow.PartReturned{}, p.backErrs[len(p.faults)-1]
			}
			return p.returns[min(len(p.faults), len(p.returns))-1], nil
		},
		taskflow.ActivityPartEnd: func(context.Context, string) (taskflow.PartEnded, error) {
			step("end")
			if len(p.ends) == 0 {
				return taskflow.PartEnded{}, nil
			}
			e := p.ends[0]
			p.ends = p.ends[min(1, len(p.ends)-1):]
			return e, nil
		},
		taskflow.ActivityPartIdle: func(_ context.Context, _ string, _ time.Time) (taskflow.PartIdled, error) {
			step("idle")
			return p.idled, p.idleErr
		},
		taskflow.ActivityPartUnpause: func(context.Context, string) error { step("unpause"); return nil },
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

// A move outside the base layer that changes no stored data pauses nothing. The
// others wait for quiet and a backup before the merge. A move of stored data tells
// the guard its end. For a move of the nodes their job is waited for before the
// judgment. Nodes without Base is a card that an older factoryd opened.
func TestAPartsMoveMergesAndIsJudged(t *testing.T) {
	newPartRig(t, nil).want(t, "done", partDone, nil, "open", "land", "judge")
	newPartRig(t, func(p *partRig) { p.opened.Data = true }).want(t, "done", partDone, nil, "open", "pause", "backup", "land", "judge", "end")
	newPartRig(t, func(p *partRig) { p.opened.Nodes = true }).want(t, "done", partDone, nil, "open", "pause", "land", "nodes", "judge", "unpause")
	newPartRig(t, func(p *partRig) { p.opened.Base = true }).want(t, "done", partDone, nil, "open", "pause", "backup", "land", "judge")
	newPartRig(t, func(p *partRig) { p.opened.Nodes, p.opened.Base = true, true }).want(t, "done", partDone, nil, "open", "pause", "backup", "land", "nodes", "judge", "unpause")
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
	newPartRig(t, func(p *partRig) { p.opened.Base, p.backup = true, "no etcd snapshot" }).
		want(t, "failed", "no etcd snapshot", []bool{false}, "open", "pause", "backup")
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

// A card that the new factoryd opened and the old one took past the backup has no
// marker of it in its history, so the run goes on as it did.
func TestAMoveFromBeforeTheBaseLayersBackupGoesOn(t *testing.T) {
	before := func(nodes bool) *partRig {
		p := newPartRig(t, func(p *partRig) { p.opened.Base, p.opened.Nodes = true, nodes })
		p.env.OnGetVersion("part-base-backup", workflow.DefaultVersion, workflow.Version(1)).Return(workflow.DefaultVersion)
		return p
	}
	before(false).want(t, "done", partDone, nil, "open", "land", "judge")
	before(true).want(t, "done", partDone, nil, "open", "pause", "land", "nodes", "judge", "unpause")
}

// The pause of a move of the base layer that changes no stored data ends before a
// human is asked about its return, and the ask does not say that it stands.
func TestAStuckMoveOfTheBaseLayerEndsItsPauseFirst(t *testing.T) {
	p := newPartRig(t, func(p *partRig) {
		p.opened.Base, p.judgeWhy = true, "the chain is red"
		p.returns = []taskflow.PartReturned{{Took: true, Why: "The revert did not merge: a conflict"}}
	})
	p.env.RegisterDelayedCallback(func() {
		if len(p.steps) == 0 || p.steps[len(p.steps)-1] != "unpause" || len(p.tripInputs) != 1 {
			t.Errorf("steps %v and %d asks while the human is asked, want the pause ended", p.steps, len(p.tripInputs))
		}
	}, 2*time.Hour)
	p.answerRevertAfter(3*time.Hour, 701, cases.ActKeepRoll)
	const asked = "The move failed: the chain is red. The revert did not merge: a conflict" + orKeep
	p.want(t, "done", asked+"; a human kept the change, so it stays live", nil, "open", "pause", "backup", "land", "judge", "return", "unpause")
	p.asked(t, asked)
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

const (
	pauseStands = ". The whole factory waits for your answer: no session, check or merge starts until the move is over"
	keepIt      = "“Keep the change” to keep the new version"
	orKeep      = ". Choose “Merge the revert” to put the old version back, or " + keepIt
	mustGo      = ". The new version cannot stay. "
	remove      = "Remove the cause, then choose “Merge the revert”"
	byHand      = "Follow “By hand” in k8s/platform/part-guard/README.md, then choose “Merge the revert”"
	lookAgain   = ". Remove the cause, then choose “Merge the revert”: the factory looks again. A close of this card ends it as it is"
)

// asked checks the reasons of the cases that a human got, and which of them
// take Keep the change for an answer.
func (p *partRig) asked(t *testing.T, want ...string) {
	t.Helper()
	var got []string
	for _, in := range p.tripInputs {
		got = append(got, in.Reason)
		if noKeep := !strings.HasSuffix(in.Reason, keepIt); in.Extra[cases.FactNoKeep] != noKeep {
			t.Errorf("no_keep = %v for %q", in.Extra[cases.FactNoKeep], in.Reason)
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("asks %q, want %q", got, want)
	}
}

// While a return of a data move does not hold, the question says that the
// pause stands. Nothing is restored, so the new version can stay.
func TestAStuckDataMoveSaysThatThePauseStands(t *testing.T) {
	p := newPartRig(t, func(p *partRig) {
		p.opened.Data, p.judgeWhy = true, "the chain is red"
		p.returns = []taskflow.PartReturned{{Took: true, Why: "The restore of the part's data failed: no space left"}}
	})
	p.answerRevertAfter(3*time.Hour, 701, cases.ActKeepRoll)
	const asked = "The move failed: the chain is red. The restore of the part's data failed: no space left" + pauseStands + orKeep
	p.want(t, "done", asked+"; a human kept the change, so it stays live", nil, "open", "pause", "backup", "land", "judge", "return", "end")
	p.asked(t, asked)
}

// The card of a data move ends only once the guard let the move go, whatever
// the human chose: Keep over a restore that ran on, a close, and a judgment that
// passed. The one way out is the return.
func TestADataMoveDoesNotEndWhileTheGuardHoldsIt(t *testing.T) {
	held := taskflow.PartEnded{Why: "Flux is stopped", NoKeep: true, ByHand: true}
	const ask = "The move cannot end: Flux is stopped" + pauseStands + mustGo + byHand
	for name, tc := range map[string]struct {
		change func(*partRig)
		steps  []string
		asks   []string
		reason string
	}{
		"a human kept the change meanwhile": {
			change: func(p *partRig) {
				p.judgeWhy = "the chain is red"
				p.returns = []taskflow.PartReturned{{Took: true, Why: "The restore of the part's data failed: no answer"}, {Took: true, Said: "The factory put 1.0 back"}}
				p.answerRevertAfter(1*time.Hour, 701, cases.ActKeepRoll)
				p.answerRevertAfter(2*time.Hour, 702, cases.ActMergeRevert)
			},
			steps:  []string{"judge", "return", "end", "return", "end"},
			asks:   []string{"The move failed: the chain is red. The restore of the part's data failed: no answer" + pauseStands + orKeep, ask},
			reason: "the chain is red. The factory put 1.0 back",
		},
		"a human closed the card meanwhile": {
			change: func(p *partRig) {
				p.judgeWhy = "the chain is red"
				p.returns = []taskflow.PartReturned{{Took: true, NoKeep: true, Why: "The revert did not merge: a conflict"}, {Took: true, Said: "The factory put 1.0 back"}}
				p.env.RegisterDelayedCallback(func() {
					p.env.SignalWorkflow(stepnames.SignalIssueClosed, activityio.TaskSignal{Author: "sebastian"})
				}, time.Hour)
				p.answerRevertAfter(2*time.Hour, 702, cases.ActMergeRevert)
			},
			steps:  []string{"judge", "return", "end", "return", "end"},
			asks:   []string{"The move failed: the chain is red. The revert did not merge: a conflict" + pauseStands + mustGo + remove, ask},
			reason: "the chain is red. The factory put 1.0 back",
		},
		"the judgment passed": {
			change: func(p *partRig) { p.answerRevertAfter(2*time.Hour, 701, cases.ActMergeRevert) },
			steps:  []string{"judge", "end", "return", "end"},
			asks:   []string{ask},
			reason: "Flux is stopped. The factory put 1.0 back",
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPartRig(t, func(p *partRig) {
				p.opened.Data, p.ends = true, []taskflow.PartEnded{held, {}}
				tc.change(p)
			})
			p.want(t, "failed", tc.reason, []bool{true}, append([]string{"open", "pause", "backup", "land"}, tc.steps...)...)
			p.asked(t, tc.asks...)
		})
	}
}

// The heal pass sends the merge of the move and a close of the card again on
// every pass while the card waits. Neither answers the question: the card waits
// on, and a close that a human made asks again once.
func TestTheHealPassAnswersNoQuestionAboutAReturn(t *testing.T) {
	held := taskflow.PartEnded{Why: "Flux is stopped", NoKeep: true}
	p := newPartRig(t, func(p *partRig) {
		p.opened.Data, p.judgeWhy, p.ends = true, "the chain is red", []taskflow.PartEnded{held, {}}
		p.returns = []taskflow.PartReturned{{Took: true, NoKeep: true, Why: "The revert did not merge: a conflict"}, {Took: true, Said: "The factory put 1.0 back"}}
	})
	closed := p.env.Now().Add(time.Hour)
	for m := range 120 {
		p.env.RegisterDelayedCallback(func() {
			p.env.SignalWorkflow(stepnames.SignalPRMerged, activityio.TaskSignal{Author: "factoryd heal pass", PR: 9})
			if m >= 60 {
				p.env.SignalWorkflow(stepnames.SignalIssueClosed, activityio.TaskSignal{Author: "sebastian", At: closed})
			}
		}, time.Duration(m)*time.Minute+time.Second)
	}
	p.answerRevertAfter(3*time.Hour, 702, cases.ActMergeRevert)
	p.want(t, "failed", "the chain is red. The factory put 1.0 back", []bool{true}, "open", "pause", "backup", "land", "judge", "return", "end", "return", "end")
	if len(p.tripInputs) != 2 {
		t.Errorf("%d questions, want the first and one after the close", len(p.tripInputs))
	}
}

// A run that starts again and cannot read its move asks the guard all the same.
func TestAMoveThatCannotBeReadStillAsksTheGuard(t *testing.T) {
	p := newPartRig(t, nil)
	p.env.RegisterActivityWithOptions(func(context.Context, string) (taskflow.PartOpened, error) {
		return taskflow.PartOpened{}, activityio.TerminalError("the project file names no part litellm")
	}, activity.RegisterOptions{Name: taskflow.ActivityPartOpen, DisableAlreadyRegisteredCheck: true})
	p.want(t, "failed", "the move did not start: the project file names no part litellm", []bool{false}, "end")
}

// A run that starts again on a closed card does not know its move, and an
// earlier run may have asked the guard: the card asks before it ends.
func TestAClosedCardAsksTheGuardWhenItsRunStartsAgain(t *testing.T) {
	for _, state := range []activityio.RunState{{PRClosed: true}, {IssueClosed: true}} {
		p := newPartRig(t, func(p *partRig) {
			state.Status, state.Source, state.Part = "in-review", p.state.Source, true
			p.state = state
			p.ends = []taskflow.PartEnded{{Why: "Flux is stopped", ByHand: true}, {}}
		})
		p.answerRevertAfter(time.Hour, 701, cases.ActMergeRevert)
		p.want(t, "failed", "Flux is stopped. The factory put 1.0 back", []bool{true}, "end", "return", "end")
		p.asked(t, "The move cannot end: Flux is stopped"+pauseStands+". "+byHand+" to put the old version back, or "+keepIt)
	}
}

// A return that broke off may have put the old version back, so Keep the change
// is no answer: the card would end done over an old version on main.
func TestABrokenReturnDoesNotOfferToKeepTheChange(t *testing.T) {
	const broke = "The move failed: the chain is red. The return did not run: Forgejo is away"
	for name, tc := range map[string]struct {
		change func(*partRig)
		way    string
		steps  []string
	}{
		"no data":     {func(*partRig) {}, lookAgain, []string{"open", "land", "judge", "return", "return"}},
		"stored data": {func(p *partRig) { p.opened.Data = true }, pauseStands + mustGo + remove, []string{"open", "pause", "backup", "land", "judge", "return", "return", "end"}},
		"the nodes": {func(p *partRig) { p.opened.Nodes = true }, lookAgain,
			[]string{"open", "pause", "land", "nodes", "judge", "return", "idle", "unpause", "return", "idle", "unpause", "unpause"}},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPartRig(t, func(p *partRig) {
				p.judgeWhy, p.backErrs = "the chain is red", []error{activityio.TerminalError("Forgejo is away")}
				tc.change(p)
			})
			p.answerRevertAfter(3*time.Hour, 701, cases.ActMergeRevert)
			p.want(t, "failed", "the chain is red. The factory put 1.0 back", []bool{true}, tc.steps...)
			p.asked(t, broke+tc.way)
		})
	}
}

// When only the end of the pause failed, the card's close is what helps, and the
// question names no other way.
func TestAPauseThatDoesNotEndAsksForTheCardsClose(t *testing.T) {
	p := newPartRig(t, func(p *partRig) { p.opened.Nodes, p.nodesWhy = true, "a node failed" })
	tries := 0
	p.env.RegisterActivityWithOptions(func(context.Context, string) error {
		if tries++; tries == 1 {
			return activityio.TerminalError("no store")
		}
		return nil
	}, activity.RegisterOptions{Name: taskflow.ActivityPartUnpause, DisableAlreadyRegisteredCheck: true})
	p.answerRevertAfter(3*time.Hour, 701, cases.ActMergeRevert)
	p.want(t, "failed", "a node failed. The factory put 1.0 back", []bool{true}, "open", "pause", "land", "nodes", "return", "idle", "return", "idle")
	p.asked(t, "The move failed: a node failed. The factory put 1.0 back. The whole factory is still paused, because the end of the pause failed (no store). Close this card to end the pause")
}

// A failed move of the nodes ends its pause after its return, once the job
// rests. A job that stopped by itself drops no version. The pause ends too when
// the wait does not, and the human's question comes after that: the pin is back,
// so Merge the revert looks again and Keep is no answer.
func TestAFailedMoveOfTheNodesEndsItsPauseAfterTheReturn(t *testing.T) {
	steps := []string{"open", "pause", "land", "nodes", "return", "idle", "unpause"}
	newPartRig(t, func(p *partRig) { p.opened.Nodes, p.nodesWhy, p.idled.Runs = true, "a node failed", "No node runs 1.1" }).
		want(t, "failed", "a node failed. The factory put 1.0 back. No node runs 1.1", []bool{true}, append(steps, "unpause")...)
	newPartRig(t, func(p *partRig) { p.opened.Nodes, p.nodesWhy, p.again = true, "the job stopped", true }).
		want(t, "failed", "the job stopped. The factory put 1.0 back", []bool{false}, append(steps, "unpause")...)
	for said, change := range map[string]func(*partRig){
		"These nodes run 1.1: sf-1. The job works on sf-2": func(p *partRig) {
			p.idled = taskflow.PartIdled{Runs: "These nodes run 1.1: sf-1", Why: "The job works on sf-2"}
		},
		"The wait for the job node-update broke off: the project file names no part talos": func(p *partRig) {
			p.idleErr = activityio.TerminalError("the project file names no part talos")
		},
	} {
		p := newPartRig(t, func(p *partRig) {
			p.opened.Nodes, p.nodesWhy = true, "a node failed"
			change(p)
		})
		p.during["unpause"] = func() { p.idled, p.idleErr = taskflow.PartIdled{Runs: "No node runs 1.1"}, nil }
		p.answerRevertAfter(3*time.Hour, 701, cases.ActMergeRevert)
		p.want(t, "failed", "a node failed. The factory put 1.0 back. No node runs 1.1", []bool{true}, append(steps, "return", "idle", "unpause", "unpause")...)
		p.asked(t, "The move failed: a node failed. The factory put 1.0 back. "+said+lookAgain)
	}
}

// A revert that did not merge leaves the new version on main, so the job may go
// on. When a human must decide, the factory works on,
// and the question names no pause.
func TestAStuckMoveOfTheNodesLiftsThePause(t *testing.T) {
	p := newPartRig(t, func(p *partRig) {
		p.opened.Nodes, p.judgeWhy = true, "the chain is red"
		p.returns = []taskflow.PartReturned{{PR: 10, Took: true, Why: "The revert did not merge: a conflict"}}
	})
	p.answerRevertAfter(3*time.Hour, 701, cases.ActKeepRoll)
	const asked = "The move failed: the chain is red. The revert did not merge: a conflict" + orKeep
	p.want(t, "done", asked+"; a human kept the change, so it stays live and pull request #10 is closed", nil,
		"open", "pause", "land", "nodes", "judge", "return", "idle", "unpause", "unpause")
	p.asked(t, asked)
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
	if len(p.tripInputs) != 1 || p.tripInputs[0].Kind != casekinds.CaseRollRevert || p.tripInputs[0].Reason != "The move failed: the chain is red. The revert did not merge: a conflict"+orKeep {
		t.Errorf("asks %+v, want one that names the failure and the return's", p.tripInputs)
	}
	p = newPartRig(t, stuck)
	p.answerRevertAfter(3*time.Hour, 701, cases.ActKeepRoll)
	p.want(t, "done", "The move failed: the chain is red. The revert did not merge: a conflict"+orKeep+"; a human kept the change, so it stays live and pull request #10 is closed", nil,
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
