package taskflow

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// keysCard tells whether the run's card is its key's card in its plan: a
// card the plan filed, or its successor (versionSuccessorIsItsKeysCard).
// It goes last in a branch's condition, so a history that never reaches
// the branch records no marker.
func (t *taskRun) keysCard() bool {
	return t.source == kernel.SourcePlan || t.planCard &&
		workflow.GetVersion(t.ctx, "successor-is-its-keys-card", workflow.DefaultVersion, versionSuccessorIsItsKeysCard) >= versionSuccessorIsItsKeysCard
}

// askedAgainCase tells whether case c, not the case the run waits on, asks
// that case's question again, as its Again names it, and so becomes the
// wait's case (versionAskedAgainCase). It goes last in a branch's
// condition, so a history whose signals carry no Again records no marker.
func (t *taskRun) askedAgainCase(c *activityio.CaseSignal) bool {
	return t.caseID != 0 && c.CaseID != t.caseID && c.Again == t.caseID &&
		workflow.GetVersion(t.ctx, "asked-again-case", workflow.DefaultVersion, versionAskedAgainCase) >= versionAskedAgainCase
}

// waitEnd ends a wait for a human on its own, with no answer: a cap's
// own end (capWait) or an image's arrival (imageReady). name says what
// ended it, and said are the instants name names.
type waitEnd interface {
	start(t *taskRun)
	add(sel workflow.Selector)
	over() bool
	stop()
	name() string
	said() kernel.Moments
}

// awaitHuman escalates the task with stop s and the agent's choices, if any, and
// blocks, at no cost, until a human answers on the issue (a comment newer
// than the escalation and the rest of its burst, or a change request on
// the task's PR) or a terminal signal decides the task. answer is the
// change requests; the human's answers go to t.answers,
// or into answer before it, each tagged with the escalation's question,
// its first line, as Reconcile tags it (answersFrom).
func (t *taskRun) awaitHuman(s cases.Stop, choices []string) (final, why string, answer []string) {
	return t.awaitHumanUntil(s, choices, nil)
}

// awaitHumanAgain is awaitHuman of a healed run that asks question again
// (healedReason), the one Reconcile read as the last asked; its answers
// answer question, as Reconcile tags them.
func (t *taskRun) awaitHumanAgain(question string, choices []string) (final, why string, answer []string) {
	question = cmp.Or(question, cases.EscalationQuestion(HealedReason))
	if err := t.ask(restartStop, question, choices); err != nil {
		return "failed", escalateFailed + activityio.ErrMessage(err), nil
	}
	return t.awaitAnswer(question, nil)
}

// restartStop asks a restarted run's standing question again.
var restartStop = cases.Stop{Reason: HealedReason, Again: cases.AgainRestart}

// HealedReason is what a healed run waiting for a human asks again.
const HealedReason = "factoryd restarted while the task waited for a human; the question above still stands."

// awaitHumanUntil is awaitHuman that also ends, with no answer, when end
// does, and nil never does. A stop rung 0
// resolved waits for nothing (versionCases).
func (t *taskRun) awaitHumanUntil(s cases.Stop, choices []string, end waitEnd) (final, why string, answer []string) {
	question := cases.EscalationQuestion(s.Reason)
	if t.askFacts != nil && t.askFacts.Question != "" {
		question = t.askFacts.Question
	}
	if err := t.ask(s, question, choices); err != nil {
		return "failed", escalateFailed + activityio.ErrMessage(err), nil
	}
	if t.resolution != nil {
		return "", "", nil
	}
	t.roomWait = t.waitsOnRoom(s.Kind)
	defer func() { t.roomWait = false }()
	return t.awaitAnswer(question, end)
}

// waitsOnRoom reports whether a wait on a stop of kind k ends only by
// room (casekinds.RoomKind, versionRoomWait).
func (t *taskRun) waitsOnRoom(k casekinds.CaseKind) bool {
	return casekinds.RoomKind(k) && workflow.GetVersion(t.ctx, "room-wait", workflow.DefaultVersion, versionRoomWait) >= versionRoomWait
}

// ask escalates the task with stop s, whose reason asks question, and the
// agent's choices, if any: only comments newer than its comment answer
// it (activityio.AnswerOf). The stop opens its case (OpenTrip). The
// resolution of one rung 0 resolved is the run's, and no one was asked,
// else the run waits on the case and its ask's comment. At versionCaseQueue
// a wait that comes to a case whose answer came while the run waited on
// another takes it at once, as one taken live. A card at its turn that
// waits for the human leaves the merge queue (versionHumanWaitQueue); a
// stop answered at once is no wait, and the card keeps its turn.
func (t *taskRun) ask(s cases.Stop, question string, choices []string) error {
	t.resolution, t.caseID = nil, 0
	var out cases.TripOutcome
	in := s.Input()
	if t.askFacts != nil {
		in.Asked, t.askFacts = t.askFacts, nil
	}
	in.TaskID, in.Choices, in.Head, in.CheckinStop, in.Death = t.taskID, choices, t.head, t.checkinStop, t.death
	if t.floorModel != nil && workflow.GetVersion(t.ctx, "trip-model", workflow.DefaultVersion, versionTripModel) >= versionTripModel {
		in.Model = *t.floorModel
	}
	t.checkinStop = ""
	if t.tripMark != nil {
		if in.Extra == nil {
			in.Extra = map[string]any{}
		}
		in.Extra[activityio.FactCheckinMark], t.tripMark = *t.tripMark, nil
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityOpenTrip, in).Get(t.ctx, &out); err != nil {
		return err
	}
	if out.Resolution != nil {
		t.resolution = out.Resolution
		return nil
	}
	t.caseID, t.escalation = out.CaseID, out.Comment
	t.anchors = append(t.anchors, activityio.Anchor{Comment: t.escalation, Question: question})
	if q, ok := t.resolvedQueue[out.CaseID]; ok && t.caseQueue >= versionCaseQueue {
		// the answer came while the run waited on another case: this wait
		// takes it at once, as one taken live (versionCaseQueue)
		delete(t.resolvedQueue, out.CaseID)
		res := q.signal.Res
		t.resolution = &res
		if note := strings.TrimSpace(res.Note); note != "" || q.signal.Comment != 0 {
			t.insertAnswer(t.resolutionKey(q.signal.CaseID, q.signal.Comment), activityio.AnswerText(q.signal.By, question, cmp.Or(note, res.Sentence()), q.at))
		}
	}
	if t.resolution == nil && t.inTurn && t.humanWaitQueue >= versionHumanWaitQueue {
		t.leaveForHuman(humanWaitLeft)
	}
	return nil
}

// newestAnchor is the comment of the newest question the run asked.
func (t *taskRun) newestAnchor() int64 {
	var newest int64
	for _, a := range t.anchors {
		if !a.Request {
			newest = max(newest, a.Comment)
		}
	}
	return newest
}

// awaitAnswer is awaitHumanUntil's wait for the answer to the escalation
// asked last, which asked question. A person's replan of a direct coding
// card ends it with the switch to the planner. The case's resolution
// (case_resolved) ends it at once, as does that of the case that asks its
// question again, which becomes the wait's (versionAskedAgainCase), its
// note an answer under the comment that carries it, so the webhook's copy
// of that comment is no second answer. A plain comment is a continue with
// it as the note, and a wait that ends on its own withdraws its case.
func (t *taskRun) awaitAnswer(question string, end waitEnd) (final, why string, answer []string) {
	if end != nil {
		end.start(t)
		defer end.stop()
	}
	wake := []string{stepnames.SignalPRMerged, stepnames.SignalPRClosed, stepnames.SignalIssueClosed, stepnames.SignalChangesRequested, stepnames.SignalHumanComment, stepnames.SignalCaseResolved, stepnames.SignalCaseFaced}
	t.inCaseWait, t.kept = true, nil
	defer t.leaveWait("")
	replans := t.replans()
	if replans {
		wake = append(wake, stepnames.SignalToPlan)
	}
	// resolved: a case_resolved of the wait's case came (versionCases)
	resolved := false
	pass := func() (heard []int64, stop bool) {
		if final, why, stop = t.decided(); stop {
			return nil, true
		}
		// before the comments: a switch records those that came with it
		// as written before it
		if replans {
			if sw, step, ok := t.takeToPlan(); ok {
				if final, why, stop = t.switchFromWait(sw, step, "waiting-human"); stop {
					return nil, true
				}
			}
		}
		var shown activityio.TaskSignal
		var replay []activityio.TaskSignal
		for workflow.GetSignalChannel(t.ctx, stepnames.SignalCaseFaced).ReceiveAsync(&shown) {
			if t.takeFaced(shown, question) {
				replay, t.kept = append(replay, t.kept...), nil
			}
			shown = activityio.TaskSignal{}
		}
		var done activityio.TaskSignal
		for workflow.GetSignalChannel(t.ctx, stepnames.SignalCaseResolved).ReceiveAsync(&done) {
			if c := done.Case; c != nil && c.CaseID != 0 {
				t.answerBeside(c.CaseID, c.Res)
			}
			switch c := done.Case; {
			case c != nil && t.caseID != 0 && (c.CaseID == t.caseID || t.askedAgainCase(c)):
				t.caseID = c.CaseID
				res := c.Res
				t.resolution, resolved = &res, true
				if note := strings.TrimSpace(res.Note); note != "" || c.Comment != 0 {
					t.insertAnswer(t.resolutionKey(c.CaseID, c.Comment), activityio.AnswerText(c.By, question, cmp.Or(note, res.Sentence()), done.At))
				}
				heard = append(heard, c.Comment)
			case c != nil && c.CaseID != 0:
				t.queueResolved(*c, done.At)
			}
			done = activityio.TaskSignal{}
		}
		var take func(sig activityio.TaskSignal)
		take = func(sig activityio.TaskSignal) {
			if t.caseID != 0 && t.escalation == 0 && sig.Comment > t.newestAnchor() && t.caseHeld() {
				// the face's comment is unknown, and this reply is newer than
				// every question asked: it may answer the face, which the
				// store holds when its signal is late or lost
				switch face := t.caseState(); {
				case face.Comment != 0:
					if t.takeFaced(activityio.TaskSignal{Author: kernel.FactoryDecider, Comment: face.Comment, Case: &activityio.CaseSignal{CaseID: t.caseID, Rung: 3, By: kernel.FactoryDecider, Comment: face.Comment}}, question) {
						kept := t.kept
						t.kept = nil
						for _, e := range kept {
							take(e)
						}
					}
				case face.Ended:
					// no face comes: the replies kept for one go now
					t.fileKept()
				default:
					t.kept = append(t.kept, sig)
					return
				}
			}
			if t.fileAnswer(sig, t.escalation) {
				return
			}
			if !t.counted(stepnames.SignalHumanComment, sig) {
				return
			}
			if slices.Contains(t.answerKeys, activityio.AnswerKey{Escalation: t.escalation, Comment: sig.Comment}) {
				return // the webhook's copy of a resolution's comment
			}
			if t.roomWait {
				// words give no room: they wait for the session the room
				// starts, and the ask stands
				t.insertAnswer(activityio.AnswerKey{Escalation: t.escalation, Comment: sig.Comment}, activityio.AnswerText(sig.Author, question, sig.Body, sig.At))
				return
			}
			if t.resolution == nil {
				t.resolution = &cases.Resolution{Action: cases.ActContinue, Note: sig.Body}
			}
			heard = append(heard, sig.Comment)
			t.insertAnswer(activityio.AnswerKey{Escalation: t.escalation, Comment: sig.Comment}, activityio.AnswerText(sig.Author, question, sig.Body, sig.At))
			return
		}
		for _, sig := range replay {
			take(sig)
		}
		var sig activityio.TaskSignal
		for workflow.GetSignalChannel(t.ctx, stepnames.SignalHumanComment).ReceiveAsync(&sig) {
			take(sig)
		}
		answer = append(answer, t.drainChanges()...)
		return heard, false
	}
	for {
		sel := workflow.NewSelector(t.ctx)
		for _, n := range wake {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
		}
		if end != nil {
			end.add(sel)
		}
		sel.Select(t.ctx)
		heard, stop := pass()
		if stop {
			t.leaveWait("the run ended: " + why)
			return final, why, nil
		}
		if resolved {
			return "", "", answer
		}
		if len(heard) > 0 && t.awaitBurst(wake, pass, heard) {
			return final, why, nil
		}
		if len(heard) > 0 || len(answer) > 0 || end != nil && end.over() {
			switch {
			case len(heard) > 0:
			case len(answer) == 0:
				t.endCase(end.name(), end.said())
			default:
				t.leaveWait("reviewer " + t.changesBy + " requested changes")
			}
			return "", "", answer
		}
	}
}

// takeFaced takes a case_faced signal (versionCaseFaced, read where the
// signal is taken, so a run that waited on a case before the change takes
// it as well): the comment of a face posted after the trip returned
// becomes the escalation the wait counts replies after, and the comment of
// the gate beside the checks whose ask the case is. The face of the case
// that asks the wait's question again makes that case the wait's
// (versionAskedAgainCase). It answers whether the wait's own case was
// faced.
func (t *taskRun) takeFaced(sig activityio.TaskSignal, question string, stopped ...*besideRun) bool {
	c := sig.Case
	if c == nil || c.Comment == 0 || workflow.GetVersion(t.ctx, "case-faced", workflow.DefaultVersion, versionCaseFaced) < versionCaseFaced {
		return false
	}
	for _, f := range slices.Concat(t.beside, stopped) {
		if f.caseID == c.CaseID && f.comment == 0 {
			f.comment = c.Comment
			t.anchors = append(t.anchors, activityio.Anchor{Comment: c.Comment, Question: cases.EscalationQuestion(f.asked.Reason)})
		}
	}
	if t.askedAgainCase(c) {
		t.caseID = c.CaseID
	}
	if t.caseID == 0 || c.CaseID != t.caseID || c.Comment <= t.escalation {
		return false
	}
	t.escalation = c.Comment
	t.anchors = append(t.anchors, activityio.Anchor{Comment: c.Comment, Question: question})
	return true
}

// takeResolution is the resolution the last wait took, which it clears:
// nil for none.
func (t *taskRun) takeResolution() *cases.Resolution {
	res := t.resolution
	t.resolution = nil
	if res != nil && len(res.Verdicts) > 0 && workflow.GetVersion(t.ctx, "case-verdicts", workflow.DefaultVersion, versionCaseVerdicts) >= versionCaseVerdicts {
		t.checkinVerdicts = append(t.checkinVerdicts, res.Verdicts)
		if len(t.reviews) > 0 {
			t.reviews[len(t.reviews)-1].Verdicts = res.Verdicts
		}
	}
	return res
}

// resolutionKey is the answer key of case caseID's resolution, carried by
// comment: one that carries none names its case (versionCaseHeld), so the
// answer of a later case with none, as rung 1's, is not taken for a copy.
func (t *taskRun) resolutionKey(caseID, comment int64) activityio.AnswerKey {
	k := activityio.AnswerKey{Escalation: t.escalation, Comment: comment}
	if comment == 0 && t.caseHeld() {
		k.CaseID = caseID
	}
	return k
}

// caseHeld reports whether the run is at versionCaseHeld.
func (t *taskRun) caseHeld() bool {
	return workflow.GetVersion(t.ctx, "case-held", workflow.DefaultVersion, versionCaseHeld) >= versionCaseHeld
}

// caseState reads the face of the case the run waits on from the store
// (versionCaseHeld); none when the read fails.
func (t *taskRun) caseState() cases.CaseState {
	var face cases.CaseState
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityCaseState, t.caseID).Get(t.ctx, &face); err != nil {
		workflow.GetLogger(t.ctx).Warn("read the case's face", "task", t.taskID, "case", t.caseID, "error", err)
	}
	return face
}

// fileKept files each reply kept for a face that did not come under the
// question it answers, or records it as no answer.
func (t *taskRun) fileKept() {
	kept := t.kept
	t.kept = nil
	for _, sig := range kept {
		if !(t.fileAnswer(sig, t.escalation)) {
			t.counted(stepnames.SignalHumanComment, sig)
		}
	}
}

// leaveWait leaves the wait on a case awaitAnswer is in: the replies kept
// for a face are filed, and for why, what moved the run on with no answer
// of the case, the case ends (versionCaseHeld). "" ends no case.
func (t *taskRun) leaveWait(why string) {
	if !t.inCaseWait {
		return
	}
	t.inCaseWait = false
	t.fileKept()
	if why != "" && t.caseID != 0 && t.caseHeld() {
		t.endCase(why, nil)
	}
}

// endCase withdraws the case the run waits on for reason, whose instants
// said holds (versionCases). A reason that names no instant passes none,
// so its input reads as the inputs recorded before reasons named any.
func (t *taskRun) endCase(reason string, said kernel.Moments) {
	args := []any{t.caseID, reason}
	if len(said) > 0 {
		args = append(args, said)
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityEndCase, args...).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("end the case", "task", t.taskID, "case", t.caseID, "error", err)
	}
}

// fileAnswer files sig, a human comment, under the escalation it answers
// by the comments' ids (activityio.AnswerOf), whichever wait reads it, unless that
// is waiting, the escalation comment a wait reads its own answers for:
// with the human's answers, and for a gate beside
// the checks whose question it answers, as answered. false: sig answers
// waiting's escalation, or none.
func (t *taskRun) fileAnswer(sig activityio.TaskSignal, waiting int64) bool {
	a := activityio.AnswerOf(t.anchors, sig.Comment)
	if a == nil || a.Comment == waiting {
		return false
	}
	detail := map[string]any{"signal": stepnames.SignalHumanComment, "author": sig.Author, "comment": sig.Comment, "answers": a.Comment}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "signal", detail).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record signal", "error", err)
	}
	t.insertAnswer(activityio.AnswerKey{Escalation: a.Comment, Comment: sig.Comment}, activityio.AnswerText(sig.Author, a.Question, sig.Body, sig.At))
	if i := slices.IndexFunc(t.beside, func(f *besideRun) bool { return f.asked.Reason != "" && f.comment == a.Comment }); i >= 0 {
		t.beside[i].answered = true
	}
	return true
}

// insertAnswer puts text, the answer k names, among the human's answers
// in activityio.AnswerKey's order, ahead of those Reconcile rebuilt before this run,
// as Reconcile rebuilds them (answersFrom). An answer it holds already, as
// the webhook's copy of a resolution's comment, goes in once
// (versionCases).
func (t *taskRun) insertAnswer(k activityio.AnswerKey, text string) {
	if slices.Contains(t.answerKeys, k) {
		return
	}
	i := slices.IndexFunc(t.answerKeys, func(o activityio.AnswerKey) bool { return k.Compare(o) < 0 })
	if i < 0 {
		i = len(t.answerKeys)
	}
	t.answers = slices.Insert(t.answers, i, text)
	t.answerKeys = slices.Insert(t.answerKeys, i, k)
}

// queueResolved keeps c, the answer of a case the run does not wait on,
// for the wait that comes to the case (versionCaseQueue).
func (t *taskRun) queueResolved(c activityio.CaseSignal, at time.Time) {
	if t.caseQueue < versionCaseQueue {
		return
	}
	if t.resolvedQueue == nil {
		t.resolvedQueue = map[int64]queuedCase{}
	}
	t.resolvedQueue[c.CaseID] = queuedCase{signal: c, at: at}
}

// drainReverify reads the answers that came during the approval wait
// (versionApprovalReverify): true when one asks to check the work again
// (ActReverify). Another answer waits for the wait that comes to its case.
func (t *taskRun) drainReverify() bool {
	again := false
	var done activityio.TaskSignal
	for workflow.GetSignalChannel(t.ctx, stepnames.SignalCaseResolved).ReceiveAsync(&done) {
		if c := done.Case; c != nil && c.CaseID != 0 {
			t.answerBeside(c.CaseID, c.Res)
			if c.Res.Action == cases.ActReverify {
				again = true
			} else {
				t.queueResolved(*c, done.At)
			}
		}
		done = activityio.TaskSignal{}
	}
	return again
}

// awaitBurst holds a wait whose pass took heard, the first comments of an
// answer, until the answering party has posted nothing for answerQuiet,
// at the latest answerMax after them, so an answer in parts lands whole;
// once the wait took the comment the console names whole
// (SignalAnswerWhole) it resumes at once. wake are the wait's signals;
// pass takes what a wake brought and returns the comments that answer,
// or stop when it ended the wait otherwise, which awaitBurst reports.
func (t *taskRun) awaitBurst(wake []string, pass func() (heard []int64, stop bool), heard []int64) bool {
	end := workflow.Now(t.ctx).Add(answerMax)
	timerCtx, cancel := workflow.WithCancel(t.ctx)
	defer func() { cancel() }()
	quiet := workflow.NewTimer(timerCtx, answerQuiet)
	var whole int64
	for {
		closed := false
		sel := workflow.NewSelector(t.ctx)
		for _, n := range append([]string{stepnames.SignalAnswerWhole}, wake...) {
			sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
		}
		sel.AddFuture(quiet, func(workflow.Future) { closed = true })
		sel.Select(t.ctx)
		var sig activityio.TaskSignal
		for workflow.GetSignalChannel(t.ctx, stepnames.SignalAnswerWhole).ReceiveAsync(&sig) {
			whole = max(whole, sig.Comment)
		}
		more, stop := pass()
		heard = append(heard, more...)
		if stop || closed || slices.Contains(heard, whole) {
			return stop
		}
		if len(more) > 0 {
			cancel()
			timerCtx, cancel = workflow.WithCancel(t.ctx)
			quiet = workflow.NewTimer(timerCtx, min(answerQuiet, end.Sub(workflow.Now(t.ctx))))
		}
	}
}

// answerQuiet and answerMax bound an answer in parts:
// an answer longer than MaxAnswer travels as several comments.
const (
	answerQuiet = 30 * time.Second
	answerMax   = 3 * time.Minute
)

// awaitPoster asks the issue's author for what the agent needs (reason:
// the agent's information request) and waits for the answer.
func (t *taskRun) awaitPoster(reason string) (final, why string, changes []string) {
	args := []any{t.taskID, reason}
	if t.askFacts != nil {
		// a request from before the typed facts schedules the inputs it
		// always did
		args = append(args, t.askFacts)
	}
	t.askFacts = nil
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRequestInfo, args...).Get(t.ctx, &t.infoRequest); err != nil {
		return "failed", "request information: " + activityio.ErrMessage(err), nil
	}
	t.anchors = append(t.anchors, activityio.Anchor{Comment: t.infoRequest, Request: true, Question: reason})
	return t.waitPoster(workflow.Now(t.ctx))
}

// waitPoster blocks, at no cost, until the issue's author (or a writer)
// comments after the information request of since (and the burst that
// comment opens is over), a reviewer asks for changes, a terminal signal
// decides the task, a person's replan sends a direct card to the planner,
// or activityio.InfoWait after since passes: then the issue closes
// as not reproducible and the task ends closed. An answer goes to
// t.posterInfo; changes are the change requests.
func (t *taskRun) waitPoster(since time.Time) (final, why string, changes []string) {
	timerCtx, cancel := workflow.WithCancel(t.ctx)
	defer cancel()
	var expiry workflow.Future
	if left := activityio.InfoWait - workflow.Now(t.ctx).Sub(since); left > 0 {
		expiry = workflow.NewTimer(timerCtx, left)
	}
	wake := []string{stepnames.SignalPRMerged, stepnames.SignalPRClosed, stepnames.SignalIssueClosed, stepnames.SignalChangesRequested, stepnames.SignalHumanComment, stepnames.SignalPosterComment}
	replans := t.replans()
	if replans {
		wake = append(wake, stepnames.SignalToPlan)
	}
	pass := func() (heard []int64, stop bool) {
		if final, why, stop = t.decided(); stop {
			return nil, true
		}
		if replans {
			if sw, step, ok := t.takeToPlan(); ok {
				if final, why, stop = t.switchFromWait(sw, step, "waiting-poster"); stop {
					return nil, true
				}
			}
		}
		for _, n := range []string{stepnames.SignalHumanComment, stepnames.SignalPosterComment} {
			var sig activityio.TaskSignal
			for workflow.GetSignalChannel(t.ctx, n).ReceiveAsync(&sig) {
				if t.answersInfoRequest(n, sig) {
					heard = append(heard, sig.Comment)
					t.posterInfo, t.answerComments = append(t.posterInfo, activityio.PosterText(sig.Author, sig.Body)), append(t.answerComments, sig.Comment)
				}
			}
		}
		changes = append(changes, t.drainChanges()...)
		return heard, false
	}
	for {
		expired := expiry == nil
		if !expired {
			sel := workflow.NewSelector(t.ctx)
			for _, n := range wake {
				sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
			}
			sel.AddFuture(expiry, func(workflow.Future) { expired = true })
			sel.Select(t.ctx)
		}
		heard, stop := pass()
		if stop || len(heard) > 0 && t.awaitBurst(wake, pass, heard) {
			return final, why, nil
		}
		if len(heard) > 0 || len(changes) > 0 {
			return "", "", changes
		}
		if expired {
			if err := workflow.ExecuteActivity(t.short, stepnames.ActivityCloseNotReproduced, t.taskID).Get(t.ctx, nil); err != nil {
				return "failed", "close as not reproducible: " + activityio.ErrMessage(err), nil
			}
			return "closed", activityio.NotReproducedClose, nil
		}
	}
}

// answersInfoRequest records a comment signal received while waiting on
// the issue's author and reports whether it answers the request: newer
// than its comment.
func (t *taskRun) answersInfoRequest(name string, sig activityio.TaskSignal) bool {
	counts := t.infoRequest != 0 && sig.Comment > t.infoRequest
	detail := map[string]any{"signal": name, "author": sig.Author, "comment": sig.Comment}
	if !counts {
		detail["ignored"] = "older than the information request"
	}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "signal", detail).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record signal", "error", err)
	}
	return counts
}

// imageWait is how long a card parked on an image waits before a human
// hears of it.
const imageWait = 24 * time.Hour

// parkOnImage parks the card on the image tool goes into (ParkForTool),
// for tool "" on the image its card names, and holds it there: the park's
// question goes to a human, its note to the next session at once; else
// the card waits for the image (awaitImage). notes are the next session's
// findings.
func (t *taskRun) parkOnImage(tool, need string) (final, why string, answer, notes []string) {
	var p activityio.ToolPark
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityParkForTool, t.taskID, tool, need).Get(t.ctx, &p); err != nil {
		return "failed", "park on an image: " + activityio.ErrMessage(err), nil, nil
	}
	switch {
	case p.Ask != "":
		final, why, answer = t.awaitHuman(cases.Stop{Reason: p.Ask, Kind: casekinds.CaseImageWait}, nil)
		return final, why, answer, nil
	case p.Note != "":
		return "", "", nil, []string{p.Note}
	}
	return t.awaitImage(p.Park, workflow.Now(t.ctx), "")
}

// awaitImage holds the card parked on p.Target, at no cost, until the
// imager's image_ready of this park, a terminal signal or a person's
// replan of a direct card; imageWait after since it asks a
// human, whose answer ends the park on the card's image as it is, while
// the image's arrival ends that wait too. asked: a healed run's question
// of that ask, asked again. A park the imager woke already ends at once.
// The image's arrival puts the card on it (ImageArrived); a switch to the
// planner left the park already (BecomePlan); every other end leaves the
// park (leavePark).
func (t *taskRun) awaitImage(p activityio.ImagePark, since time.Time, asked string) (final, why string, answer, notes []string) {
	ready := &imageReady{park: p}
	ready.start(t)
	if p.WokenAt != nil {
		ready.sig = &activityio.TaskSignal{Image: p.Target, Refusal: p.Refused}
	}
	if left := imageWait - workflow.Now(t.ctx).Sub(since); asked == "" && ready.sig == nil && left > 0 {
		timerCtx, cancel := workflow.WithCancel(t.ctx)
		timer := workflow.NewTimer(timerCtx, left)
		for expired := false; !expired && ready.sig == nil; {
			sel := workflow.NewSelector(t.ctx)
			for _, n := range []string{stepnames.SignalPRMerged, stepnames.SignalPRClosed, stepnames.SignalIssueClosed} {
				sel.AddReceive(workflow.GetSignalChannel(t.ctx, n), func(workflow.ReceiveChannel, bool) {})
			}
			if t.replans() {
				sel.AddReceive(workflow.GetSignalChannel(t.ctx, stepnames.SignalToPlan), func(workflow.ReceiveChannel, bool) {})
			}
			ready.add(sel)
			sel.AddFuture(timer, func(workflow.Future) { expired = true })
			sel.Select(t.ctx)
			if final, why, ok := t.decided(); ok {
				cancel()
				t.leavePark(p)
				return final, why, nil, nil
			}
			if t.replans() {
				// the switch leaves the park (BecomePlan)
				if sw, step, ok := t.takeToPlan(); ok {
					if final, why, done := t.switchFromWait(sw, step, "waiting-image"); done {
						cancel()
						return final, why, nil, nil
					}
				}
			}
		}
		cancel()
	}
	if ready.sig == nil {
		if asked != "" {
			if err := t.ask(restartStop, asked, nil); err != nil {
				t.leavePark(p)
				return "failed", escalateFailed + activityio.ErrMessage(err), nil, nil
			}
			final, why, answer = t.awaitAnswer(asked, ready)
		} else {
			final, why, answer = t.awaitHumanUntil(ImageWaitAsk(p), nil, ready)
		}
		if final != "" || ready.sig == nil {
			if t.switched == nil {
				t.leavePark(p)
			}
			return final, why, answer, nil
		}
	}
	if ready.sig.Refusal != "" {
		t.leavePark(p)
		return "", "", answer, []string{activityio.ToolRefused(p.Tool, ready.sig.Refusal)}
	}
	var line string
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityImageArrived, t.taskID, p.Target, p.Tool).Get(t.ctx, &line); err != nil {
		return "failed", "take the image: " + activityio.ErrMessage(err), nil, nil
	}
	if line != "" {
		notes = []string{line}
	}
	return "", "", answer, notes
}

const ImageWaited = "The card has waited 24 h for image "

// ImageWaitAsk is the question of park p after imageWait.
func ImageWaitAsk(p activityio.ImagePark) cases.Stop {
	if p.ToolTask == "" {
		return cases.Stop{Kind: casekinds.CaseImageWait, Reason: fmt.Sprintf(ImageWaited+"%[1]s, which has no pin in force: is its build stuck, or is it no longer declared?\n"+
			"Why: the card names image %[1]s and starts once the factory pins it.\n"+
			"Recommendation: see that %[2]s declares %[1]s and the image builds; answer to try the session again, or close this issue to end the card.", p.Target, sessionfacts.ImagesPath)}
	}
	return cases.Stop{Kind: casekinds.CaseImageWait, Facts: map[string]any{cases.FactToolCard: int(p.ToolIssue), cases.FactTool: p.Tool}, Reason: fmt.Sprintf(ImageWaited+"%[1]s, which tool card #%[2]d adds %[3]s to: is #%[2]d or the image's build stuck?\n"+
		"Why: the card restarts on image %[1]s once #%[2]d has merged and the factory has built and pinned the image.\n"+
		"Recommendation: see that #%[2]d merges and the image builds; answer to run the next session on the card's image as it is, or close this issue to end the card.",
		p.Target, p.ToolIssue, p.Tool)}
}

// imageReady ends a park's waits on the imager's image_ready of it: its
// image and its park's time; an earlier park's signal is passed over.
type imageReady struct {
	park activityio.ImagePark
	ctx  workflow.Context
	sig  *activityio.TaskSignal
}

func (r *imageReady) start(t *taskRun) { r.ctx = t.ctx }

func (r *imageReady) name() string { return "the imager answered the park on image " + r.park.Target }

func (r *imageReady) said() kernel.Moments { return nil }

func (r *imageReady) add(sel workflow.Selector) {
	if r.sig != nil {
		return
	}
	sel.AddReceive(workflow.GetSignalChannel(r.ctx, stepnames.SignalImageReady), func(c workflow.ReceiveChannel, _ bool) {
		var s activityio.TaskSignal
		c.Receive(r.ctx, &s)
		if s.Image == r.park.Target && s.At.Equal(r.park.CreatedAt) {
			r.sig = &s
		}
	})
}

func (r *imageReady) over() bool { return r.sig != nil }

func (r *imageReady) stop() {}

// leavePark ends park p without its image: the card waits on its tool
// card no more (LeaveImagePark). A leave that fails after the activity's
// retries blocks none of the card's work: its timeline notes that the
// issue's dependency on the tool card stays.
func (t *taskRun) leavePark(p activityio.ImagePark) {
	if p.ToolTask == "" {
		return
	}
	err := workflow.ExecuteActivity(t.short, stepnames.ActivityLeaveImagePark, t.taskID, p.ToolTask).Get(t.ctx, nil)
	if err == nil {
		return
	}
	detail := map[string]any{"image": p.Target, "tool_card": p.ToolTask, "dependency_kept": activityio.ErrMessage(err)}
	if err := workflow.ExecuteActivity(t.short, stepnames.ActivityRecordStep, t.taskID, "image_park", detail).Get(t.ctx, nil); err != nil {
		workflow.GetLogger(t.ctx).Warn("record the image park's kept dependency", "task", t.taskID, "error", err)
	}
}
