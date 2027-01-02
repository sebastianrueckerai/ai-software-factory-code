package factoryd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"encoding/json"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/sessionfacts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
	"go.temporal.io/sdk/temporal"
)

// ActInput is one answer: by whom, how it reached the factory (ViaConsole,
// ViaChat, "" for ViaFactoryd), on which rung, and on which case of the
// card (0 for an action on a card that waits on no case, such as a fund
// while it runs).
type ActInput struct {
	TaskID string
	CaseID int64
	By     string
	Via    string
	Rung   int
	Res    cases.Resolution
	// Read, Found and CostEUR are what the rung's step read, found and
	// cost; they land on the in-progress step of Rung that Act ends.
	Read    []cases.CaseRead
	Found   string
	CostEUR float64
	// Did are the actions the rung took before its answer, the verdicts,
	// which lead the step's own.
	Did []cases.CaseAction
	// Post posts the answer's issue comment as By and answers its id: the
	// console's, as the human, is the comment a run from before the cases
	// gate wakes on. Act calls it once the answer passed its checks and
	// its outside actions ran (a close included), before the case ends,
	// and only for an answer that resolves its case. Nil: Act posts factoryd's record
	// after the case ends, when the card has an issue, except for a human
	// card's choice, whose work the console does, and for factoryd's own
	// answers, rung 0's and rung 1's, whose steps are the case's record.
	Post func(ctx context.Context) (int64, error)
	// Work is what a human card's choice does outside factoryd: the
	// console's close, replan, re-run or hand-over, and the work of a board
	// action (boardActions). Act runs it under the case's lock once every
	// refusal has passed and the answer does not propose, so no work runs
	// for an answer Act refuses or leaves to the human. The comment it
	// posted (0 for none) is the answer's.
	Work func(ctx context.Context) (posted int64, err error)
	// Detail are keys every row of the answer carries beside Act's own,
	// which they never replace: the chat token behind a token's turn.
	Detail map[string]any
	// Refutations are the project agent's or a human's word that open
	// review findings of the card are wrong, as rung 1's answer carries its
	// own: Act reads each evidence on the case's tools, refuses an answer it
	// cannot read, and stores each as a finding_answer step for the next
	// review to judge.
	Refutations []answers.Refutation
	// Hold marks rung 2's answer through the chat's answer tool that
	// confirms no call of it held before: one of an action that cannot be undone
	// (cases.Action.Final) runs nothing (ActResult.Held). The tool's
	// action field names the act, which an agent may read as the topic it
	// answers; a door named for its act, as the close tool, holds nothing.
	Hold bool
	// Chat says rung 2 answers in a turn that holds no case, such as one a
	// human's message started: hand_up works in a case's wake alone, so a
	// refusal names ask there.
	Chat bool
}

// ActResult is what an answer did: the case as it stands after it, what
// ran outside the run and what it drew, each with its result, what it drew
// from the pool, the comment that carries it, and one line for the human
// or the chat.
type ActResult struct {
	Case    cases.Case
	Did     []cases.CaseAction
	Drawn   policy.Draw
	Comment int64
	Text    string
	// Proposed: the answer ran nothing and drew nothing; the human confirms
	// the action on the card
	Proposed bool
	// Held: rung 2's answer of an action that cannot be undone came with
	// Hold, so it ran nothing, and Text says what it will do
	Held bool
	// Slept: the case waits for its alert's clear and asks again after it
	Slept bool
}

// ErrActRefused is Act's refusal: the state that refuses the answer and
// the actions that fit.
type ErrActRefused string

func (e ErrActRefused) Error() string { return string(e) }

// agentRefused is Act's refusal of an answer an agent alone gives, below
// the human's rung: it names the keys the agent types.
func agentRefused(s string) ErrActRefused { return ErrActRefused(s) }

// outsideActions are the actions Act runs outside the run, before the
// case ends: a successor is the red main card's new repair card.
var outsideActions = []string{cases.ActRetry, cases.ActReplan, cases.ActClose, cases.ActDeployNow, cases.ActSalvage, cases.ActRunCriteria, cases.ActDropPromise, cases.ActReturnTest, cases.ActSuccessor}

// lockWithin takes mu, or gives up when ctx ends: the wait for a case's
// or a card's lock is bounded by the answer's own context.
func lockWithin(ctx context.Context, mu *sync.Mutex) error {
	for !mu.TryLock() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Millisecond):
		}
	}
	return nil
}

// AnswerHoldWait is the held-production ask's answer that waits.
const AnswerHoldWait = "hold_wait"

// keepsWaiting are the choices of a human card that answer it and leave its
// case live: the card goes on waiting, a park's "Not now" among them.
var keepsWaiting = []string{cases.AnswerPark, AnswerKeepWaiting, AnswerHoldWait}

// keepsOpen says answer res leaves case c live: a note, a criterion's verdict
// or a filed card, a decision whose request ended the case already (a
// human card's merge or rejection is its choice, which ends it), a run of
// a plan's tests, whose results settle its request, a human card's choice
// that keeps the card waiting, or a draw on the agent's question, which
// buys its answer room and answers nothing.
func keepsOpen(c cases.Case, t kernel.Task, res cases.Resolution) bool {
	return res.Action == cases.ActNote || slices.Contains(keptCaseActions, res.Action) || slices.Contains(cases.RequestEnds, res.Action) && !cases.ChoiceKind(c.Kind) ||
		res.Action == cases.ActRunCriteria && c.Kind == casekinds.CasePlanCriteria ||
		cases.ChoiceKind(c.Kind) && slices.Contains(keepsWaiting, res.Action) || cases.KindRow(c.Kind).Question && res.Action == cases.ActExtend
}

// Act is the one way a human, the chat or a rung answers a case. It reads
// the facts and refuses an action the table does not offer rung on them,
// or a draw past the rung's bounds. It runs the outside actions first, so
// a refusal of theirs leaves the case open, then has the caller post its
// comment. It ends the case and writes the draw and the step in one
// transaction, which weighs the draw against its rung's bounds again
// under the project's lock. Then it posts factoryd's comment when the
// caller posted none, records the answer and signals the run: rung 0's
// answer on a case at the human withdraws the question on the issue and
// records the withdrawal. A note
// records a step and ends nothing. A human card's case takes a value of its question's
// choices, which Act records and runs nothing for, deploy_now excepted, which
// runs outside the run. Rung 0 is factoryd's,
// and factoryd answers on rung 0 alone. Rung 2 is the project agent's:
// its answer is recorded as ChatUser, never as the human whose turn woke
// it, so no record of it reads as the human's, and its answer of an action
// that cannot be undone with Hold, once every refusal passed, runs nothing
// and says what the answer does (heldText), unless it would act on nothing,
// as a drop of promises the plan dropped already. An answer holds its case from its
// first read to its end, so a second answer on it waits, then finds it
// ended, with nothing of its own run.
func (r *ladder) Act(ctx context.Context, in ActInput) (ActResult, error) {
	switch {
	case in.Rung == 0 && in.By != kernel.FactoryDecider:
		return ActResult{}, ErrActRefused("Only the factory answers for itself. Answer as the check-in, the factory agent or a human.")
	case in.Rung != 0 && in.By == kernel.FactoryDecider:
		return ActResult{}, ErrActRefused("The factory answers for itself alone, not as " + casekinds.Who(in.Rung) + ".")
	case in.Rung != 1 && in.By == kernel.CheckinDecider:
		return ActResult{}, ErrActRefused("The check-in answers as itself alone, not as " + casekinds.Who(in.Rung) + ".")
	case in.Rung != 2 && in.By == kernel.ChatUser:
		return ActResult{}, ErrActRefused("The factory agent answers as itself alone, not as " + casekinds.Who(in.Rung) + ".")
	}
	if in.Rung == 2 {
		in.By = kernel.ChatUser
	}
	if in.Res.Overrule && in.Rung != 3 {
		return ActResult{}, ErrActRefused("Only a human overrules the review. Answer a finding you hold wrong with a refutation and its evidence, for the next review to judge, or hand the ask up.")
	}
	out, err := r.act(ctx, in)
	if in.CaseID != 0 && (err != nil || out.Case.Status == cases.CaseAtHuman && cases.KindRow(out.Case.Kind).Question && in.Res.Action == cases.ActExtend) {
		// a refused press, or a draw that left its question open: the face
		// shows what fits the state now
		r.refreshOffersOf(ctx, in.TaskID, in.CaseID)
	}
	return out, err
}

func (r *ladder) act(ctx context.Context, in ActInput) (_ ActResult, err error) {
	// a press on no case, and every room, holds the card's lock, then a
	// case's press its case's, in that order alone: two rooms on one card
	// go one after the other, by its door and by its ask
	_, gives, _ := in.Res.RoomAsk()
	for _, l := range []struct {
		on    bool
		locks *sync.Map
		key   any
	}{{in.CaseID == 0 || gives, &r.cardLocks, in.TaskID}, {in.CaseID != 0, &r.caseLocks, in.CaseID}} {
		if !l.on {
			continue
		}
		lock, _ := l.locks.LoadOrStore(l.key, &sync.Mutex{})
		mu := lock.(*sync.Mutex)
		if err := lockWithin(ctx, mu); err != nil {
			return ActResult{}, err
		}
		defer mu.Unlock()
	}
	t, repo, err := r.Task(ctx, in.TaskID)
	if err != nil {
		return ActResult{}, err
	}
	if in.Via != kernel.ViaButton {
		// a human reads a button's refusal; every other door is an agent's
		defer func() {
			switch e := err.(type) {
			case ErrActRefused:
				err = ErrActRefused(ForAgent(string(e), t))
			case ErrCaseEnded:
				e.Card = ForAgent(e.Card, t)
				err = e
			}
		}()
	}
	c, err := r.actCase(ctx, t, in)
	if err != nil {
		return ActResult{Case: c}, err
	}
	if c.Kind == casekinds.CaseArchitecture && in.Rung == 3 {
		in = r.architectOption(t, c, in)
	}
	if why := cases.EndedRefusal(t.Status, endedAlsoOf(c, t), in.Res.Action); c.ID != 0 && why != "" {
		return ActResult{Case: c}, ErrActRefused("card " + cases.ShownName(t) + " " + why)
	}
	own, err := r.ownStep(ctx, c, in)
	if err != nil {
		return ActResult{}, err
	}
	if in.By == kernel.CheckinDecider && own == 0 {
		return ActResult{Case: c}, ErrActRefused("The check-in's turn on this ask ended before its answer came, so the answer is too late.")
	}
	if _, ok := in.Res.Args["comment"]; ok {
		in.Res.Args = maps.Clone(in.Res.Args)
		delete(in.Res.Args, "comment") // the comment is the one the answer posts
	}
	res := in.Res
	if off, _ := res.Args["off_main"].(bool); res.Action == cases.ActReplan && off {
		if why := OffMainReplanRefusal(in.Rung, true); why != "" {
			return ActResult{}, ErrActRefused(why)
		}
	}
	// ownNote is the answer's note as its author wrote it, added what code puts
	// beside it for the session: the issue's record names them apart
	ownNote, added := res.Note, ""
	// a human's hand-back is the table's, as a note is: it carries their words
	choice := cases.ChoiceKind(c.Kind) && res.Action != cases.ActNote && (res.Action != cases.ActHandBack || in.Rung == 2)
	if cases.ChoiceKind(c.Kind) && res.Action == cases.ActNote && in.Rung != 0 {
		if err := r.wordsRefusal(ctx, t, c, in); err != nil {
			return ActResult{}, err
		}
	}
	var f cases.CaseFacts
	// a wait changes nothing that a human could confirm
	proposing := in.Rung == 2 && c.ID != 0 && res.Action != cases.ActNote && res.Action != cases.AnswerWait && Proposes(r.autonomyOf(t), res.Action)
	if in.Rung == 2 && !proposing && t.Track == policy.TrackPlan && !planAsk(c) && res.Action != cases.ActNote {
		// a plan case's own refusals stand below
		revision, open, err := PlannerQuestionsOpen(ctx, r.store, t.ID)
		if err != nil {
			return ActResult{}, err
		}
		if why := plans.OpenQuestionRefusal(revision, open, r.autonomyOf(t)); why != "" {
			return ActResult{}, ErrActRefused(why)
		}
	}
	// the freeze card's own retry ends its freeze: the one choice besides
	// the deploy that Act carries out itself
	thaws := choice && res.Action == cases.ActRetry && t.Source == kernel.SourceFreezeCard
	// the red main card's new repair card is the other one
	repairs := choice && res.Action == cases.ActSuccessor && t.Source == kernel.SourceStillRed
	if choice {
		if res.Action == cases.ActDeployNow {
			deploy, _ := cases.ActionByName(cases.ActDeployNow)
			if why := deploy.Applies(cases.CaseFacts{Kind: c.Kind}, res); why != "" {
				return ActResult{}, ErrActRefused(why)
			}
		}
		if thaws {
			f.FreezeCard = t.ID
		}
		why, err := r.humanChoice(ctx, t, c, in)
		if err != nil {
			return ActResult{}, err
		}
		if why != "" {
			return ActResult{}, ErrActRefused(why)
		}
	} else {
		if f, err = r.FactsAtCase(ctx, t, c); err != nil {
			return ActResult{}, err
		}
		if planAsk(c) && in.Rung != 3 {
			revision, _ := sessionfacts.ToInt(c.Facts["revision"])
			off, err := RevisionTakesOffMain(ctx, r.store, t.ID, revision)
			if err != nil {
				return ActResult{}, err
			}
			if why := plans.PlanAnswerRefusal(in.Rung, f.Autonomy, c.Kind == casekinds.CasePlanConfirmation, off, cardfaces.OutcomeCase(c), true); why != "" {
				return ActResult{}, ErrActRefused(why)
			}
			if res.Action != cases.ActNote {
				index, _ := sessionfacts.ToInt(c.Facts["index"])
				return ActResult{}, agentRefused(fmt.Sprintf("`case_id` %d is the plan's %s: answer it with the `answer` tool (`revision` %d, `question` %d), note it, or hand it up with `hand_up`. `%s` answers no plan question without answering the plan.",
					c.ID, strings.ReplaceAll(string(c.Kind), "_", " "), revision, index, res.Action))
			}
		}
		if why := rungRefusal(c, f, in.Rung); why != "" {
			return ActResult{}, agentRefused(why)
		}
		if why := settleRefusal(c, f, in); why != "" {
			return ActResult{}, ErrActRefused(why)
		}
		if why := actRefusal(f, in, cases.ShownName(t)); why != "" {
			return ActResult{}, ErrActRefused(why)
		}
		if in.Rung == 2 && in.Hold && !proposing && cases.FinalAction(res.Action) {
			text, held, err := r.heldText(ctx, t, c, f, in)
			if err != nil || held {
				return ActResult{Case: c, Held: held, Text: text}, err
			}
		}
		if len(in.Refutations) > 0 {
			did, err := r.actRefutations(ctx, t, repo, c, f, in)
			if err != nil {
				return ActResult{}, err
			}
			in.Did = append(in.Did, did...)
		}
		before, after := r.sessionParts(f, in)
		added = strings.Join(slices.Concat(before, after), "\n\n")
		ownNote = in.Res.Note
		in.Res.Note = r.sessionNote(f, in)
		res = in.Res
	}
	if proposing {
		steps, err := r.store.CaseSteps(ctx, c.ID)
		if err != nil {
			return ActResult{}, err
		}
		if i := slices.IndexFunc(steps, func(st cases.CaseStep) bool {
			return st.Rung == 2 && st.Outcome == cases.StepHandedUp && slices.ContainsFunc(st.Did, func(a cases.CaseAction) bool { return a.Result == resultProposed || a.Result == resultRecommended })
		}); i >= 0 {
			what := "proposal"
			if slices.ContainsFunc(steps[i].Did, func(a cases.CaseAction) bool { return a.Result == resultRecommended }) {
				what = "recommendation"
			}
			return ActResult{}, agentRefused(fmt.Sprintf("`case_id` %d already carries your %s of %s: the human decides it on the card.", c.ID, what, cases.AnswerWords(steps[i].Decision)))
		}
		return r.propose(ctx, t, c, in, own, ownNote)
	}
	if IsBoardAction(res.Action) && in.Work == nil {
		return ActResult{}, ErrActRefused("`" + res.Action + "` is the console's work: take it from the board or the chat")
	}
	if res.Action == cases.ActRerunChecks && c.Kind == casekinds.CaseMergeApproval && in.Work == nil {
		// the run waits on the request's own signal, which the console's work sends
		return ActResult{}, ErrActRefused("`" + cases.ActRerunChecks + "` on a merge ask needs the re-run's work, which only an answer on the case in the console carries, from the board or the chat")
	}
	via := cmp.Or(in.Via, kernel.ViaFactoryd)
	if choice {
		if wait, err := r.sleeps(ctx, t, res); err != nil || wait > 0 {
			if err != nil {
				return ActResult{}, err
			}
			in.Via = via
			return r.sleep(ctx, t, c, in, own, wait)
		}
		if answer, target := cases.ChoiceTarget(res.Action); answer == cases.AnswerSame {
			if err := r.joinCard(ctx, t, target, in.By, in.Res.Note); err != nil {
				return ActResult{Case: c}, err
			}
		}
	}
	var out ActResult
	var draw *CaseDraw
	if !choice || res.Action == cases.ActDeployNow || thaws || repairs {
		if out.Did, err = r.actOutside(ctx, t, f, in); err != nil {
			return out, err
		}
		if res.Action == cases.ActSalvage {
			// the card ended: its run hears nothing, and the case names the successor
			t.Status = "closed"
			in.Res.Args = out.Did[0].Args
			res = in.Res
		}
	}
	if !choice {
		if draw = r.caseDraw(t, f, c, in, via); draw != nil {
			if draw.RunGrants, err = r.runGrants(ctx, c, *draw); err != nil {
				return out, err
			}
		}
	}
	// a re-run of a merge case's checks with its work decides the request,
	// whose decision ends the case and whose signal the run takes
	byRequest := in.Work != nil && res.Action == cases.ActRerunChecks && c.Kind == casekinds.CaseMergeApproval
	ends := c.ID != 0 && !keepsOpen(c, t, res) && !byRequest
	answers := ends && res.Action != cases.ActWithdraw
	if choice && c.ID != 0 && t.Kind == "human" {
		// every choice taken writes how the issue's close ends the card, which
		// can reach the intake before the case ends: the newest choice holds,
		// so a Not now after a failed End the card leaves no closed behind
		err := r.store.SetCaseFacts(ctx, c.ID, map[string]any{EndsFact: humanEnd(res.Action)})
		if errors.Is(err, kernel.ErrNotFound) {
			// the case ended since it was read: done only if this answer's
			// outside actions ended it
			if c, err = r.store.CaseByID(ctx, c.ID); err != nil {
				return out, err
			}
			return r.ranEnd(ctx, t, in, out, ErrCaseEnded{Case: c, Card: cases.ShownName(t)})
		}
		if err != nil {
			return out, err
		}
	}
	var worked int64
	if in.Work != nil {
		if worked, err = in.Work(ctx); err != nil {
			return r.ranEnd(ctx, t, in, out, err)
		}
		if IsBoardAction(res.Action) {
			out.Did = append(out.Did, cases.CaseAction{Action: res.Action, Args: res.Args, Result: res.Sentence()})
		}
	}
	posts := answers && in.Post != nil && worked == 0
	out.Comment = worked
	if res.Action == cases.ActClose && !choice {
		closeT := t
		if cases.PlanWaitCase(c, t) {
			// the wait's Close closes the failed card, whose end lets the
			// plan close. A stage that no card lands closes with the plan
			if failed, ok, err := r.store.Task(ctx, c.StateKey); err != nil {
				return out, err
			} else if ok && failed.Status == "failed" {
				closeT = failed
			}
		}
		closed, err := r.closeCard(ctx, closeT, in, posts)
		if err != nil {
			return r.ranEnd(ctx, t, in, out, err)
		}
		out.Did = append(out.Did, closed)
	}
	if posts {
		if out.Comment, err = in.Post(ctx); err != nil {
			return r.ranEnd(ctx, t, in, out, err)
		}
	}
	var drew []cases.CaseAction
	if draw != nil {
		drew = drawActions(res, *draw)
	}
	if in.Res.Overrule {
		// the findings end before the run hears the answer: its next review
		// reads them overruled
		if err := r.overrule(ctx, t, in, f); err != nil {
			return r.ranEnd(ctx, t, in, out, err)
		}
	}
	if err := r.actWrite(ctx, t, c, in, own, slices.Concat(in.Did, out.Did, drew), out.Comment, draw, ends); err != nil {
		return r.ranEnd(ctx, t, in, out, err)
	}
	if res.Action == cases.ActConfirmAudit && in.Rung == 3 {
		if err := r.confirmAudit(ctx, t, in, f); err != nil {
			return out, err
		}
	}
	out.Did = append(out.Did, drew...)
	if draw != nil {
		out.Drawn = draw.Extend.Plus(policy.Draw{EUR: draw.FundEUR})
	}
	out.Case = c
	if c.ID != 0 {
		if out.Case, err = r.store.CaseByID(ctx, c.ID); err != nil {
			log.Printf("task %s: case %d after %s's %s: %v", t.ID, c.ID, in.By, res.Action, err)
			out.Case = c
		}
	}
	out.Text = actText(in, t, c, res, out.Did)
	// rung 0 answers a case at the human only once a row fires on it anew
	// (Retake): to the human, a withdrawal among them, the question is
	// withdrawn
	taken := in.Rung == 0 && c.Status == cases.CaseAtHuman
	if !answers && !taken {
		return out, nil
	}
	if out.Comment == 0 && t.IssueNumber != 0 && res.Action != cases.ActClose && !choice && !slices.Contains(boardActions, res.Action) && in.By != kernel.FactoryDecider && in.By != kernel.CheckinDecider && in.By != kernel.ArchitectDecider {
		if out.Comment, err = r.forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, t.IssueNumber, r.answerComment(t, in.By, res, ownNote, added)); err != nil {
			log.Printf("task %s: factoryd's comment of %s's %s on case %d: %v", t.ID, in.By, res.Action, c.ID, err)
		}
	}
	said := cmp.Or(strings.TrimSpace(res.Note), res.Sentence())
	kind := kernel.EventQuestionAnswered
	detail := map[string]any{"action": res.Action, "case_id": c.ID, "answer": said}
	switch {
	case taken:
		kind, detail = kernel.EventQuestionWithdrawn, cases.WithdrawnRow(c, said, res.Moments)
		detail["action"] = res.Action
		if id, err := r.PostWithdrawal(ctx, t, c, said); err != nil {
			log.Printf("task %s: the withdrawal comment of case %d: %v", t.ID, c.ID, err)
		} else if id != 0 {
			detail["withdrawal"] = id
		}
	case draw != nil && draw.Extend.Sessions > 0:
		kind = kernel.EventSessionGranted
	}
	if kind != kernel.EventQuestionWithdrawn {
		if m := res.Moments.In(said); len(m) > 0 {
			detail["moments"] = m
		}
	}
	if out.Comment != 0 {
		detail["comment"] = out.Comment
	}
	if choice {
		detail["value"] = res.Action
	}
	beside(detail, in.Detail)
	r.timeline.RecordRow(ctx, t.ID, kind, in.By, via, detail)
	if !answers || !runHears(t, c) {
		return out, nil
	}
	r.signalRun(ctx, t.ID, stepnames.SignalCaseResolved, resolvedSignal(in, res, c, out.Comment))
	if out.Comment != 0 {
		r.signalRun(ctx, t.ID, stepnames.SignalAnswerWhole, activityio.TaskSignal{Author: in.By, Comment: out.Comment})
	}
	return out, nil
}

// LeaveCaseToAct marks ctx for work that runs under Act: a store write under
// it leaves the case Act resolves to Act, the one resolver.
func LeaveCaseToAct(ctx context.Context) context.Context {
	return context.WithValue(ctx, caseLeftKey{}, true)
}

// faceUnweighed marks an ask row's face as written while the card's
// timeline could not be read: its answers leave out those the timeline
// decides, so the offers pass writes it again once the timeline reads.
const faceUnweighed = "unweighed"

// StoreMissedOffers withdraws a card's asks a newer ask on the card
// replaced (withdrawReplaced), and stores, once, the face of each case at
// the human whose ask holds none, one that reached the human before the
// register wrote its faces, or holds one written on an unread timeline
// (faceUnweighed), once it reads. It asks on the board, once, the information request a card
// waits on without its case: one asked before the board asked them, or
// whose ask failed to write. It also stores again an agent's question whose
// stored face no longer fits its caps: a cap that binds after the ask,
// lifts at its reset or by a raise, or gives way to another, within a
// pass, once the facts are read whole (readWhole), and an alert's card whose
// choices changed with the other open cards (refreshChoices). A background pass
// reads the live facts of each.
func (r *ladder) StoreMissedOffers(ctx context.Context) {
	waiting, err := r.store.ListTasksByStatus(ctx, "waiting-human")
	if err != nil {
		log.Printf("offers pass: %v", err)
		return
	}
	posters, err := r.store.ListTasksByStatus(ctx, "waiting-poster")
	if err != nil {
		log.Printf("offers pass: %v", err)
		return
	}
	for _, t := range posters {
		// a request still running asks itself
		lock := r.requestLock(t.ID)
		if !lock.TryLock() {
			continue
		}
		a, err := r.newestInfoRequest(ctx, t.ID)
		if err == nil && a != nil {
			err = r.askRequest(ctx, t, *a)
		}
		lock.Unlock()
		if err != nil {
			log.Printf("offers pass: task %s: the information request's ask: %v", t.ID, err)
		}
	}
	for _, t := range slices.Concat(waiting, posters) {
		open, err := r.store.OpenCasesOf(ctx, t.ID)
		if err != nil {
			log.Printf("offers pass: task %s: %v", t.ID, err)
			continue
		}
		for _, c := range r.withdrawReplaced(ctx, t, open) {
			if c.Status == cases.CaseAtHuman && liveChoices(t) {
				r.refreshChoices(ctx, t, c)
			}
			if c.Status != cases.CaseAtHuman || !AnswersByOffers(c) {
				continue
			}
			ask, found := r.CaseAsk(ctx, c)
			unweighed := ask.Detail[faceUnweighed] != nil
			question := found && ask.Detail["story"] != nil && !unweighed && cases.KindRow(c.Kind).Question
			if !found || ask.Detail["story"] != nil && !question && !unweighed {
				continue
			}
			f, err := r.FactsAtCase(ctx, t, c)
			if err != nil {
				log.Printf("offers pass: case %d: %v", c.ID, err)
				continue
			}
			if unweighed && slices.Contains(f.Partial, cases.PartialTimeline) {
				continue
			}
			face, err := r.liveFace(ctx, t, c, f)
			if err != nil {
				log.Printf("offers pass: case %d: %v", c.ID, err)
				continue
			}
			if question {
				// a question's face follows its caps both ways, on facts
				// read whole
				stored, _ := cardfaces.StoredFace(ask.Detail)
				if !f.ReadWhole() || face.Ask == stored.Ask && slices.Equal(answerKeys(face.Answers), answerKeys(stored.Answers)) {
					continue
				}
			}
			keys := cardfaces.FaceKeys(face)
			if slices.Contains(f.Partial, cases.PartialTimeline) {
				keys[faceUnweighed] = true
			}
			if err := r.store.SetCaseFace(ctx, c.ID, keys); err != nil {
				log.Printf("task %s: the face of case %d: %v", t.ID, c.ID, err)
			}
		}
	}
}

// refreshChoices stores the face of card t's case c at the human again when
// the choices it shows are no longer those its state offers.
func (r *ladder) refreshChoices(ctx context.Context, t kernel.Task, c cases.Case) {
	live, err := r.withOffers(ctx, t, c)
	if err != nil {
		log.Printf("offers pass: the choices of case %d: %v", c.ID, err)
		return
	}
	if slices.Equal(cardfaces.StoredChoices(live), cardfaces.StoredChoices(c)) {
		return
	}
	if err := r.store.SetCaseFacts(ctx, c.ID, map[string]any{"offers": live.Facts["offers"]}); err != nil {
		log.Printf("offers pass: the choices of case %d: %v", c.ID, CaseEnded(err))
		return
	}
	r.refreshOffers(ctx, t, live, cases.FactsOf(live))
}

// withdrawReplaced ends each of card t's live cases that an answer on the
// card ends and a newer one of them at the human replaced: an answer on
// the card ends its newest live ask only (NewestAskCase), so an older one
// can never be answered. A newer case still on a rung replaces nothing
// yet, as its rung may settle it. A case Act is answering is Act's to
// end, and the next pass takes it. It answers the cases left.
func (r *ladder) withdrawReplaced(ctx context.Context, t kernel.Task, open []cases.Case) []cases.Case {
	var newest int64
	for _, c := range open {
		if cases.AnsweredOnCard(c.Kind) && c.Status == cases.CaseAtHuman {
			newest = max(newest, c.ID)
		}
	}
	return slices.DeleteFunc(open, func(c cases.Case) bool {
		if !cases.AnsweredOnCard(c.Kind) || c.ID >= newest {
			return false
		}
		unlock, ok := r.TryLockCase(c.ID)
		if !ok {
			return false
		}
		defer unlock()
		if err := r.EndCase(ctx, c.ID, "a newer ask on the card replaced it", nil); err != nil {
			log.Printf("offers pass: task %s: case %d: %v", t.ID, c.ID, err)
			return false
		}
		return true
	})
}

// TryLockCase takes case id's answer lock, which Act holds from its first read
// to its end, and answers how to release it; false when it is held.
func (r *ladder) TryLockCase(id int64) (func(), bool) {
	lock, _ := r.caseLocks.LoadOrStore(id, &sync.Mutex{})
	mu := lock.(*sync.Mutex)
	return mu.Unlock, mu.TryLock()
}

// refreshOffersOf stores the face of case caseID anew when it is still at
// the human after Act failed a press on it, whatever refused it: the face then
// shows what fits the state the refusal named.
func (r *ladder) refreshOffersOf(ctx context.Context, taskID string, caseID int64) {
	t, _, err := r.Task(ctx, taskID)
	if err != nil {
		return
	}
	c, err := r.store.CaseByID(ctx, caseID)
	if err != nil || c.Status != cases.CaseAtHuman || !AnswersByOffers(c) {
		return
	}
	if f, err := r.FactsAtCase(ctx, t, c); err == nil {
		r.refreshOffers(ctx, t, c, f)
	}
}

// refreshOffers stores the face of case c anew on facts f; on facts whose
// timeline could not be read it stores nothing, so the offers pass weighs
// them again.
func (r *ladder) refreshOffers(ctx context.Context, t kernel.Task, c cases.Case, f cases.CaseFacts) {
	if slices.Contains(f.Partial, cases.PartialTimeline) {
		return
	}
	face, err := r.liveFace(ctx, t, c, f)
	if err == nil {
		err = r.store.SetCaseFace(ctx, c.ID, cardfaces.FaceKeys(face))
	}
	if err != nil {
		log.Printf("task %s: the face of case %d: %v", t.ID, c.ID, err)
	}
}

// liveFace is case c's face on facts f with the recommendation the rungs
// left in its steps: the steps are its record, which an ask row only
// renders, so a face that could not lead it loses it from no later one.
func (r *ladder) liveFace(ctx context.Context, t kernel.Task, c cases.Case, f cases.CaseFacts) (cardfaces.AskFace, error) {
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil {
		return cardfaces.AskFace{}, err
	}
	rec := HandedUpBy(steps, 1, "").recommend(func(s string) string { return r.untrusted(t, s) }, r.scrub)
	return FaceOf(r.fencedChoices(t, c), cases.Facts{CaseFacts: f, Card: t, Recommend: rec}), nil
}

func answerKeys(answers []cases.Answer) []string {
	out := make([]string, len(answers))
	for i, a := range answers {
		out[i] = a.Key()
	}
	return out
}

// Proposes says rung 2's answer action at autonomy state is a proposal the
// human confirms, not an action that runs: never at full auto or
// autonomous, at assisted and manual for every action a human may take. A
// merge decision below full auto is refused before it could be one
// (cases.MergeRuleRefusal). An action only the rungs take (route_approval) runs
// at every level: it asks nobody for anything the human could confirm.
func Proposes(state, action string) bool {
	if a, ok := cases.ActionByName(action); ok && !a.Rungs[3] {
		return false
	}
	switch state {
	case policy.AutonomyFullAuto, policy.AutonomyAutonomous:
		return false
	}
	return true
}

// autonomyOf is the autonomy state of card t's project.
func (r *ladder) autonomyOf(t kernel.Task) string {
	_, project, _ := r.cfg.Policy().ProjectOf(t.Repository)
	return project.AutonomyState()
}

// propose ends rung 2's step on case c handed up with the action it
// proposes, which nothing runs and nothing draws for, and puts it before
// the human preselected with note, the rung's own words, which the human
// reads as its grounds and so meet GroundsFaults first: a case still open,
// or one at the human whose rung 2 step own ends, climbs and faces once;
// any other case at the human has its face updated and one comment posted.
// The case's lock is held.
func (r *ladder) propose(ctx context.Context, t kernel.Task, c cases.Case, in ActInput, own int64, note string) (ActResult, error) {
	if faults := cases.GroundsFaults(strings.TrimSpace(note)); len(faults) > 0 {
		return ActResult{}, ErrActRefused("the note, which the human reads as the grounds of your proposal: " + strings.Join(faults, " "))
	}
	res := in.Res
	grounds := textutil.Truncate(r.scrub(strings.TrimSpace(note)), 1200)
	found := textutil.Truncate(r.scrub(in.Found), 1200)
	step := cases.CaseStep{CaseID: c.ID, Rung: 2, Actor: in.By, Outcome: cases.StepHandedUp, Found: found, Decision: res.Action, Grounds: grounds,
		Did: []cases.CaseAction{{Action: res.Action, Args: res.Args, Room: res.Room, Result: resultProposed}}, Read: kernel.NonNil(in.Read), CostEUR: in.CostEUR}
	var err error
	if own != 0 {
		step.ID = own
		err = r.store.EndCaseStep(ctx, step)
	} else {
		_, err = r.store.AppendCaseStep(ctx, step)
	}
	if err != nil {
		return ActResult{}, err
	}
	if c.Status == cases.CaseAtHuman && own == 0 {
		err = r.proposeAtHuman(ctx, t, c, HandUp{Action: res.Action, Grounds: grounds, Rung: 2, ActionRung: 2, Preselected: &step.Did[0]})
	} else {
		var f cases.CaseFacts
		head, _ := c.Facts["head"].(string)
		model, _ := c.Facts["model"].(string)
		if f, err = r.tripFacts(ctx, t, head, model); err == nil {
			r.atCaseOf(ctx, &f, t, c)
			_, err = r.Climb(ctx, t, c, f, 2, found)
		}
	}
	if err != nil {
		return ActResult{}, err
	}
	out := ActResult{Case: c, Did: step.Did, Proposed: true, Text: fmt.Sprintf("Proposed %s on %s: the human confirms it on the card.", res.Action, cases.ShownName(t))}
	if live, err := r.store.CaseByID(ctx, c.ID); err == nil {
		out.Case = live
	}
	return out, nil
}

// proposeAtHuman puts rung 2's proposal on the face card t's case already
// has at the human: the face of that case carries the recommendation and
// the preselected action, and one comment on the issue names the proposal.
func (r *ladder) proposeAtHuman(ctx context.Context, t kernel.Task, c cases.Case, up HandUp) error {
	if err := r.store.SetQuestionProposal(ctx, t.ID, c.ID, r.recommendation(t, &up), recommendedBy(&up), up.Preselected.Preselected()); err != nil {
		return err
	}
	if t.IssueNumber == 0 {
		return nil
	}
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return err
	}
	body := fmt.Sprintf("The factory agent proposes %s: %s", up.Action, up.Grounds)
	if _, err := r.forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, t.IssueNumber, r.untrusted(t, r.scrub(body))); err != nil {
		log.Printf("task %s: the comment of rung 2's proposal: %v", t.ID, err)
	}
	return nil
}

// actCase is the case in answers on card t: case id when it is live and
// t's, else none for 0. An answer with no case on a card that waits on a
// live ask case is refused: it would draw and leave the case waiting.
func (r *ladder) actCase(ctx context.Context, t kernel.Task, in ActInput) (cases.Case, error) {
	if in.CaseID == 0 {
		c, err := r.store.NewestAskCase(ctx, t.ID)
		if err == nil && c.ID != 0 {
			err = ErrActRefused(fmt.Sprintf("Card %s waits on %s: answer that ask, not the card.", cases.ShownName(t), caseRef(in.Via, "", c)))
		}
		return cases.Case{}, err
	}
	c, err := r.store.CaseByID(ctx, in.CaseID)
	if err != nil {
		return cases.Case{}, err
	}
	switch {
	case c.TaskID != t.ID:
		other, _, _ := r.store.Task(ctx, c.TaskID)
		other.ID = c.TaskID
		return cases.Case{}, ErrActRefused(fmt.Sprintf("%s is card %s's, not card %s's: answer it on its own card", caseRef(in.Via, "", c), cases.ShownName(other), cases.ShownName(t)))
	case c.Status != cases.CaseOpen && c.Status != cases.CaseAtHuman:
		return c, ErrCaseEnded{Case: c, Card: cases.ShownName(t)}
	}
	return c, nil
}

// actWrite writes answer in on card t, with what it did and the comment
// that carries it: with its case c ending, the resolution or the
// withdrawal with the draw and the step in one transaction; with none, the
// draw alone, and a note's step, which stays in progress. A draw past its
// rung's bounds is refused.
func (r *ladder) actWrite(ctx context.Context, t kernel.Task, c cases.Case, in ActInput, own int64, did []cases.CaseAction, comment int64, draw *CaseDraw, ends bool) error {
	res := in.Res
	step := cases.CaseStep{CaseID: c.ID, Rung: in.Rung, Actor: in.By, Did: did, Decision: res.Action, Grounds: res.Note, Outcome: cases.StepResolved,
		Read: in.Read, Found: in.Found, CostEUR: in.CostEUR}
	if ends {
		step.ID = own
	}
	var err error
	switch {
	case ends:
		resolution := cases.CaseResolution{By: in.By, Rung: in.Rung, Action: res.Action, Args: maps.Clone(res.Args), Reason: res.Note}
		if comment != 0 {
			if resolution.Args == nil {
				resolution.Args = map[string]any{}
			}
			resolution.Args["comment"] = comment
		}
		var sig *activityio.TaskSignal
		if res.Action == cases.ActWithdraw {
			step.Outcome = cases.StepWithdrawn
			resolution.Reason = cmp.Or(strings.TrimSpace(res.Note), "withdrawn by "+in.By)
		} else if runHears(t, c) {
			resolved := resolvedSignal(in, res, c, comment)
			sig = &resolved
		}
		err = r.store.ResolveCase(ctx, c.ID, resolution, draw, &step, sig)
	case draw != nil:
		_, err = r.store.DrawCard(ctx, t.ID, *draw)
	}
	if err == nil && c.ID != 0 && !ends {
		if res.Action == cases.ActNote {
			step.Outcome = cases.StepInProgress
		}
		_, err = r.store.AppendCaseStep(ctx, step)
	}
	var bound *cases.DrawBoundError
	var ended ErrCaseEnded
	switch {
	case errors.As(err, &bound):
		return ErrActRefused(bound.Error())
	case errors.As(err, &ended) && ended.Card == "":
		ended.Card = cases.ShownName(t)
		return ended
	}
	return err
}

// ownStep is the id of the in-progress step of in.Rung on case c, the
// newest, 0 for none: the step Act ends with its answer.
func (r *ladder) ownStep(ctx context.Context, c cases.Case, in ActInput) (int64, error) {
	if c.ID == 0 {
		return 0, nil
	}
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil {
		return 0, err
	}
	for _, st := range slices.Backward(steps) {
		if st.Rung == in.Rung && st.Outcome == cases.StepInProgress {
			return st.ID, nil
		}
	}
	return 0, nil
}

// runGrants reports whether the run waiting on case c grants the sessions
// and agent time d draws itself: a run from before the cases gate, which
// wakes on the human's comment and grants its own. A trip under the gate
// marks the case it opens with its trip fact, which an answer reads before
// any step, and writes a step of rung 0 on every case it waits on, the
// old run's case a restarted run takes among them. No older face does
// either.
func (r *ladder) runGrants(ctx context.Context, c cases.Case, d CaseDraw) (bool, error) {
	if c.ID == 0 || c.Facts["trip"] != nil || d.Extend.IsZero() {
		return false, nil
	}
	steps, err := r.store.CaseSteps(ctx, c.ID)
	if err != nil {
		return false, err
	}
	return !slices.ContainsFunc(steps, func(s cases.CaseStep) bool { return s.Rung == 0 }), nil
}

// ranEnd is act's end on err after the outside actions of out.Did ran:
// their results lead it, so the human reads what already happened. A case
// that ended meanwhile (a replan stops the card, and its run's end
// withdraws the ask) leaves the answer done: it succeeds, its text the
// results and how the case ended, and the ended case keeps a step and the
// card a question_answered row of who answered what.
func (r *ladder) ranEnd(ctx context.Context, t kernel.Task, in ActInput, out ActResult, err error) (ActResult, error) {
	var ran []string
	for _, a := range out.Did {
		if slices.Contains(outsideActions, a.Action) {
			ran = append(ran, a.Result)
		}
	}
	if len(ran) == 0 {
		return out, err
	}
	var ended ErrCaseEnded
	if !errors.As(err, &ended) {
		return out, fmt.Errorf("%s The answer stopped there: %w", strings.Join(ran, " "), err)
	}
	ended.Card = cmp.Or(ended.Card, cases.ShownName(t))
	out.Case, out.Text = ended.Case, strings.Join(append(ran, textutil.Capitalize(ended.Error())+"."), " ")
	res := in.Res
	if _, err := r.store.AppendCaseStep(ctx, cases.CaseStep{CaseID: ended.Case.ID, Rung: in.Rung, Actor: in.By, Did: kernel.NonNil(out.Did), Decision: res.Action,
		Grounds: res.Note, Outcome: cases.StepResolved, Read: in.Read, Found: in.Found, CostEUR: in.CostEUR}); err != nil {
		log.Printf("task %s: the step of %s's %s on ended case %d: %v", t.ID, in.By, res.Action, ended.Case.ID, err)
	}
	detail := map[string]any{"action": res.Action, "case_id": ended.Case.ID, "answer": cmp.Or(strings.TrimSpace(res.Note), res.Sentence())}
	if out.Comment != 0 {
		detail["comment"] = out.Comment
	}
	beside(detail, in.Detail)
	r.timeline.RecordRow(ctx, t.ID, kernel.EventQuestionAnswered, in.By, cmp.Or(in.Via, kernel.ViaFactoryd), detail)
	return out, nil
}

// resolvedSignal is the case_resolved of answer in, res as the run takes
// it, on case c, carried by comment.
func resolvedSignal(in ActInput, res cases.Resolution, c cases.Case, comment int64) activityio.TaskSignal {
	return activityio.TaskSignal{Author: in.By, Comment: comment, Case: &activityio.CaseSignal{CaseID: c.ID, Rung: in.Rung, By: in.By, Res: res, Comment: comment, Again: asksAgain(c)}}
}

// signalRun signals card taskID's run. A failed signal is logged: the
// answer stands in the store, and a case_resolved stays pending there for
// the heal pass to send again; a delivered one ends its pending row.
func (r *ladder) signalRun(ctx context.Context, taskID, name string, sig activityio.TaskSignal) {
	if err := r.cfg.Workflows.Signal(ctx, taskID, name, sig); err != nil {
		log.Printf("task %s: signal %s of %s's answer: %s", taskID, name, sig.Author, r.scrub(err.Error()))
		return
	}
	if name == stepnames.SignalCaseResolved && sig.Case != nil {
		r.settleSignal(ctx, sig.Case.CaseID, name)
	}
}

// settleSignal ends case caseID's pending signal name, which a send
// delivered.
func (r *ladder) settleSignal(ctx context.Context, caseID int64, name string) {
	if err := r.store.SettleCaseSignal(ctx, caseID, name, true); err != nil {
		log.Printf("case %d: end its delivered %s: %v", caseID, name, err)
	}
}

// EndCase withdraws case caseID for reason: the run's end of a wait that
// ended with no answer of its case (a cap turned, an image came, the run
// moved on). A case at the human, or one whose face posted on the issue
// (which the run may not have known of), is withdrawn as WithdrawQuestion
// withdraws a question, before the case ends: a row with the reason and
// the moments said holds for it, and a comment, so a retry after a
// failure posts the note the first try did not. A case still open ends
// with no row. A case that ended already, and no case (0), are no error.
func (r *ladder) EndCase(ctx context.Context, caseID int64, reason string, said kernel.Moments) error {
	if caseID == 0 {
		return nil
	}
	reason = r.scrub(reason)
	c, err := r.store.CaseByID(ctx, caseID)
	if err != nil || c.Status != cases.CaseOpen && c.Status != cases.CaseAtHuman {
		return CaseEnded(err)
	}
	if c.Status == cases.CaseAtHuman || c.CommentID != 0 {
		if _, err := r.withdrawQuestion(ctx, c.TaskID, c.CommentID, reason, said, c); err != nil {
			return err
		}
	}
	return CaseEnded(r.store.WithdrawCase(ctx, caseID, reason))
}

// CaseState reads case caseID's state: the run's wait reads it when a
// reply comes while it knows no face, as the face's signal may be late or
// lost.
func (r *ladder) CaseState(ctx context.Context, caseID int64) (cases.CaseState, error) {
	c, err := r.store.CaseByID(ctx, caseID)
	if err != nil {
		return cases.CaseState{}, err
	}
	return cases.CaseState{Comment: c.CommentID, Ended: c.Status != cases.CaseOpen && c.Status != cases.CaseAtHuman}, nil
}

// answersACase reports whether a answers a case and so needs one named:
// every action the run carries out but the room, a withdrawal, a note and
// a settle.
func answersACase(a cases.Action) bool {
	return a.InRun && a.Name != cases.ActExtend || a.Name == cases.ActWithdraw || a.Name == cases.ActNote || a.Name == cases.ActSettle
}

// confirmAudit records the audit findings a person's confirm_audit marks
// fixtures (audit-confirm): each finding at a file they named by its id,
// as its text on facts f, in an audit_finding_confirmed step with who, why
// and when. The id is the finding's identity for the box, this record and
// the gate (auditConfirmedOf). Every GateAudit of the task reads the steps off the timeline
// and settles its verdict past the findings they name, on this attempt and
// a fresh one alike, until the head's audit clears on its own. A
// confirmation stands once: one already recorded is not recorded again.
func (r *ladder) confirmAudit(ctx context.Context, t kernel.Task, in ActInput, f cases.CaseFacts) error {
	seen, err := r.auditConfirmations(ctx, t.ID)
	if err != nil {
		return err
	}
	done := map[string]bool{}
	for text := range seen {
		done[carddigest.FindingID(text)] = true
	}
	for _, id := range cases.ConfirmAuditFindings(in.Res.Args) {
		if done[id] {
			continue
		}
		detail := map[string]any{"finding": f.FindingTexts[id], "by": in.By, "why": strings.TrimSpace(in.Res.Note)}
		if err := r.timeline.Append(ctx, t.ID, stepAuditConfirmed, detail); err != nil {
			return err
		}
		done[id] = true
	}
	return nil
}

// overrule ends every review finding that stands on facts f by a human's
// word: a finding_answer step each, the answer's note its why. The next
// review reads them overruled and judges them no more.
func (r *ladder) overrule(ctx context.Context, t kernel.Task, in ActInput, f cases.CaseFacts) error {
	for _, id := range f.ReviewFindings {
		step := FindingAnswerStep{Finding: id, Text: f.FindingTexts[id], Answer: FindingOverruled, Why: strings.TrimSpace(in.Res.Note), By: in.By}
		if err := r.timeline.Append(ctx, t.ID, StepFindingAnswer, step.detail()); err != nil {
			return err
		}
	}
	return nil
}

// settleRefusal is why a human does not settle the monitor flag's case c on
// facts f, "" when they may: a flag that asks nothing ends by its fact.
func settleRefusal(c cases.Case, f cases.CaseFacts, in ActInput) string {
	face, ok := FlagFaces[f.Flag]
	if in.Rung != 3 || in.Res.Action != cases.ActSettle || c.Kind != casekinds.CaseMonitorFlag || !ok ||
		slices.ContainsFunc(face.Answers(cases.Facts{CaseFacts: f, Case: c}), func(key string) bool { return strings.HasPrefix(key, cases.ActSettle) }) {
		return ""
	}
	return "This notice asks nothing. The factory ends it once what it says is over, or once its card merges or ends. Until then, take \u201cNot now\u201d."
}

// actRefusal is why in may not answer the facts f of card, "" when it
// may: no such rung, an action the table does not hold, an action that
// answers a case on a card with none open, or the table's refusal, with
// the actions the rung may take there; past them, a room's press whose
// readout showed another room (shownRefusal).
func actRefusal(f cases.CaseFacts, in ActInput, card string) string {
	if in.Rung < 0 || in.Rung > 3 {
		return fmt.Sprintf("there is no decider %d", in.Rung)
	}
	a, ok := cases.ActionByName(in.Res.Action)
	var why string
	switch {
	case !ok:
		why = "there is no action `" + in.Res.Action + "`"
	case in.CaseID == 0 && answersACase(a):
		why = fmt.Sprintf("no ask is open on card %s, so `%s` has nothing to answer", card, a.Name)
	default:
		why = a.Refusal(f, in.Rung, in.Res)
	}
	if why == "" {
		return shownRefusal(f, in.Res)
	}
	// the merge ask's own remedies, for a rung that decides its merge
	decides := ok && f.Kind == casekinds.CaseMergeApproval && f.PROpen &&
		cases.MergeRuleRefusal(f, in.Rung, cases.ActApproveMerge) == "" && cases.FactoryMergeRefusal(f, in.Rung, cases.ActApproveMerge) == ""
	switch {
	case decides && a.Name == cases.ActApproveMerge && f.Checks == "red":
		// a factory pull request's checks run again, an agent's goes back
		remedy := "return it to the agent with what to change (`deny_merge` with `request_changes`) or close it (`deny_merge` with `reject`)"
		if f.Factory {
			remedy = "run them again (`rerun_checks`) or close it with your words (`deny_merge` with `reject`)"
		}
		return why + ", and " + casekinds.Who(in.Rung) + " may " + remedy
	case decides && a.Name == cases.ActApproveMerge && f.Checks != "green":
		return why + ", and " + casekinds.Who(in.Rung) + " may wait for them to settle or close it (`deny_merge` with `reject`)"
	case decides && a.Name == cases.ActRerunChecks && f.Checks == "green":
		return why + ", and " + casekinds.Who(in.Rung) + " may take `approve_merge` or `deny_merge` with `reject`"
	case decides && a.Name == cases.ActRerunChecks && f.Checks != "red":
		return why + ", and " + casekinds.Who(in.Rung) + " may wait for them to settle or close it (`deny_merge` with `reject`)"
	}
	var names []string
	for _, o := range Offered(f, in.Rung) {
		if in.CaseID != 0 || !answersACase(o) {
			names = append(names, "`"+o.Name+"`")
		}
	}
	switch {
	case len(names) == 0 && in.CaseID != 0:
		return why + ", and " + casekinds.Who(in.Rung) + " may take no action on this ask now"
	case len(names) == 0:
		return why + ", and " + casekinds.Who(in.Rung) + " may take no action on a card with no open ask"
	}
	return why + ", and " + casekinds.Who(in.Rung) + " may take " + textutil.AndList(names)
}

// humanChoice is why human card t's case does not take in, "" when it
// does: rung 2 or the human picks a value its question offers, with no
// room beside it. The factory's own pull request merges or closes at a
// human's press alone, and "I did it" waits for the card's open
// dependencies.
func (r *ladder) humanChoice(ctx context.Context, t kernel.Task, c cases.Case, in ActInput) (string, error) {
	switch {
	case in.Rung != 2 && in.Rung != 3:
		return fmt.Sprintf("%s may not answer a human card: the factory agent and the human may", casekinds.Who(in.Rung)), nil
	case in.Res.Room != nil:
		return fmt.Sprintf("card %s is a human card, so its answer draws nothing: answer it without the room", cases.ShownName(t)), nil
	case len(in.Res.Args) > 0 && !goesWithFiles(in.Res):
		return fmt.Sprintf("card %s is a human card, so its answer is one of its choices, with no args: answer it without them", cases.ShownName(t)), nil
	}
	takes, humans, err := r.choicesOn(ctx, t, c)
	if err != nil {
		return "", err
	}
	if alertCard(t) {
		if why, err := r.alertChoiceRefusal(ctx, t, c, in, takes, humans); err != nil || why != "" {
			return "", cmp.Or[error](err, agentRefused(why))
		}
	}
	offers := slices.Concat(takes, humans)
	offered := slices.ContainsFunc(offers, func(o cases.QuestionChoice) bool { return o.Value == in.Res.Action })
	if in.Rung == 2 && (offered || in.Res.Action == cases.ActClose) {
		if why := r.rungTwoChoiceRefusal(ctx, t, c, in.Res.Action, in.Chat); why != "" {
			return "", agentRefused(why)
		}
	}
	if liveChoices(t) && !alertCard(t) && !offered {
		return noticeRefusal(t, offers), nil
	}
	if in.Res.Action == cases.ActClose {
		return "", nil // End the card ends any other human card
	}
	switch {
	case len(offers) == 0:
		return fmt.Sprintf("card %s asks no question with choices: answer it with a note", cases.ShownName(t)), nil
	case !offered:
		return "", r.choiceRefusal(ctx, t, c, in, offers)
	case in.Res.Action != cases.AnswerDone:
		return "", nil
	}
	deps, err := r.store.OpenDependencies(ctx, t.ID)
	if err != nil || len(deps) == 0 {
		return "", err
	}
	end := "End the card (close) with your note"
	waiters, err := r.store.Dependents(ctx, t.ID)
	if err != nil {
		return "", err
	}
	if LiveDependents(waiters) > 0 {
		end += ", and the cards that wait for it ask you first"
	}
	var waits, closed []string
	for _, d := range deps {
		ref := d.TaskID
		if d.Issue != 0 {
			ref = fmt.Sprintf("#%d", d.Issue)
		}
		if d.Status == "closed" {
			closed = append(closed, ref)
			continue
		}
		waits = append(waits, fmt.Sprintf("%s (%s)", ref, d.Status))
	}
	if len(closed) > 0 {
		were := "was"
		if len(closed) > 1 {
			were = "were"
		}
		return fmt.Sprintf("card %s waits for %s, which %s closed and will never be done: %s", cases.ShownName(t), textutil.AndList(closed), were, end), nil
	}
	until := "it is"
	if len(deps) > 1 {
		until = "they are"
	}
	return fmt.Sprintf("card %s waits for %s, so its work cannot be done yet: answer Not now (park) until %s done, or %s",
		cases.ShownName(t), textutil.AndList(waits), until, end), nil
}

// EndsFact is the case fact that says how the issue's close ends the human
// card the case's answer closes: done or closed (humanEnd).
const EndsFact = "ends"

// humanEnd is how the issue's close ends a human card after answer action:
// End the card ends it closed, so the cards after it ask first, and so does an
// alert's join to another card; every other answer, "I did it" among them, ends
// it done.
func humanEnd(action string) string {
	if answer, _ := cases.ChoiceTarget(action); answer == cases.AnswerSame {
		return "closed"
	}
	if action == cases.ActClose || action == cases.AnswerDismiss {
		return "closed"
	}
	return "done"
}

// heldEnds are the choices that end a human card on no work of their own:
// they hold only once the card's condition is gone.
var heldEnds = []string{AnswerClose, cases.AnswerCheckAgain, AnswerHoldWait, cases.AnswerDismiss}

// rungTwoChoiceRefusal is why rung 2 may not take choice on human card t,
// "" when it may: the one place that says which choices stay with a human.
// They are the merge of the factory's own pull request and the end of its
// card, the human's word that work the factory does not check is done, the
// end of a plan's work card and its return to the planner, and work that comes
// off main. On a card that waits
// out of sight for its face they are also a choice that leaves it there,
// a hand-over its filer kept from an agent, and an end while factoryd
// finds the card's condition standing, or has no check of it.
func (r *ladder) rungTwoChoiceRefusal(ctx context.Context, t kernel.Task, c cases.Case, choice string, chat bool) string {
	card := cases.ShownName(t)
	up := r.passUp(t, c, choice, chat)
	factoryPR := t.PRNumber != 0 && slices.Contains([]string{cases.ActApproveMerge, cases.ActDenyMerge, cases.ActClose}, choice)
	switch {
	case factoryPR:
		return fmt.Sprintf("The factory opened pull request #%d of card %s, and no gate checked it. Only a human can merge it or end the card.", t.PRNumber, card) + up
	case choice == cases.ActClose && kernel.IsPlanCard(t):
		return fmt.Sprintf("Card %s is a plan's work for a human. Only a human can end it.", card) + up
	case choice == cases.AnswerDone:
		return fmt.Sprintf("Card %s is work for a human, and the factory does not check it. Only a human can say that it is done.", card) + up
	case choice == cases.ActHandBack:
		return fmt.Sprintf("Card %s is work for a human. Only a human can return it to its planner.", card) + up
	case strings.HasPrefix(choice, AnswerTakeOffMain+":"):
		return fmt.Sprintf("The choice `%s` of card %s takes merged work off main. Only a human can take it.", choice, card) + up
	case t.Status != "waiting-agent":
		return ""
	case choice == cases.AnswerPark || choice == AnswerKeepWaiting:
		return fmt.Sprintf("Card %s waits out of sight until a human is asked. The choice `%s` would leave it there.", card, choice) + up
	case choice == cases.AnswerGo && !alertCard(t):
		return fmt.Sprintf("The filer of card %s routed it to a human. Only a human can hand it to an agent.", card) + up
	case !slices.Contains(heldEnds, choice):
		return ""
	}
	gone, why, err := r.conditionGone(ctx, t)
	switch {
	case err != nil:
		return fmt.Sprintf("Card %s may end only when its cause is gone. The factory could not check that (%s), so you cannot take `%s` now.", card, r.scrub(err.Error()), choice) + up
	case !gone:
		return why + ". So only a human can end the card." + up
	}
	return ""
}

// passUp is how rung 2 brings choice on case c of card t to a human, in a turn
// that holds the case or, with chat, in one that does not.
func (r *ladder) passUp(t kernel.Task, c cases.Case, choice string, chat bool) string {
	if chat {
		return fmt.Sprintf(" Call `ask` to offer it to the human. Set `tool` to `answer`, and in `args` set `task_id` to %s, `case_id` to %d and `choice` to `%s`. In the `choice` of `ask`, name the answer whose press runs it.", t.ID, c.ID, choice)
	}
	return fmt.Sprintf(" Call `hand_up` with `case_id` %d and `%s` as the recommended answer.", c.ID, choice)
}

// goesWithFiles says res hands a card's work to an agent and names the files it
// changes, the one choice with an argument.
func goesWithFiles(res cases.Resolution) bool {
	answer, _ := cases.ChoiceTarget(res.Action)
	return answer == cases.AnswerGo && len(res.Args) == 1 && res.Args["files"] != nil
}

// splitChoices are those of offers, human card t's on case c, that rung 2 may take
// and those a human alone takes (rungTwoChoiceRefusal).
func (r *ladder) splitChoices(ctx context.Context, t kernel.Task, c cases.Case, offers []cases.QuestionChoice) (takes, humans []cases.QuestionChoice) {
	for _, o := range offers {
		if r.rungTwoChoiceRefusal(ctx, t, c, o.Value, false) == "" {
			takes = append(takes, o)
		} else {
			humans = append(humans, o)
		}
	}
	return takes, humans
}

// RungTwoChoices are the choices of case id's human card that rung 2 may
// take, and those a human alone takes; none for a case of another kind.
func (r *ladder) RungTwoChoices(ctx context.Context, id int64) (takes, humans []cases.QuestionChoice, err error) {
	c, err := r.store.CaseByID(ctx, id)
	if err != nil || !cases.ChoiceKind(c.Kind) {
		return nil, nil, err
	}
	t, _, err := r.Task(ctx, c.TaskID)
	if err != nil {
		return nil, nil, err
	}
	return r.choicesOn(ctx, t, c)
}

// conditionGone tells whether the condition human card t was filed for is
// gone, read from the fact its source's own closer ends it on; why says
// what stands, or that no code checks a source with no such fact.
func (r *ladder) conditionGone(ctx context.Context, t kernel.Task) (gone bool, why string, err error) {
	stands := func(format string, args ...any) string {
		return fmt.Sprintf("The cause of card %s is still there: ", cases.ShownName(t)) + fmt.Sprintf(format, args...)
	}
	short := t.SHA[:min(7, len(t.SHA))]
	switch t.Source {
	case kernel.SourceChainStall, kernel.SourceChainRepair:
		sha, status, ok, err := r.store.ChainHeadRow(ctx, t.Repository)
		if err != nil || !ok {
			// with no head row no chain stands
			return err == nil, "", err
		}
		standing := status == "pending" || status == "stalled"
		if t.Source == kernel.SourceChainRepair {
			standing = status != "success"
		}
		return sha != t.SHA || !standing, stands("the chain of %s is %s at %s", t.Repository, status, short), nil
	case kernel.SourceStillRed, kernel.SourceRerun, kernel.SourceMainFix:
		pause, paused, err := r.store.QueuePause(ctx, t.Repository)
		if err != nil || !paused || pause.FixTask == t.ID {
			return err == nil && !paused, stands("main of %s is red and its merge queue paused on it", t.Repository), err
		}
		fix, _, err := r.store.Task(ctx, pause.FixTask)
		return t.Source != kernel.SourceStillRed || fix.Status != "queued", stands("the repair card #%d of main's red has not started", fix.IssueNumber), err
	case kernel.SourceConfig:
		row, ok, err := r.store.AlertByFingerprint(ctx, alerts.AlertConfigRejected, t.SHA)
		if err != nil || !ok {
			return false, stands("the rejection of %s is not on record", short), err
		}
		current, _ := sessionfacts.ToInt(row.Detail["current"])
		return row.Verdict != "" || r.cfg.Policy().ID > int64(current), stands("no valid commit loaded after %s", short), nil
	case kernel.SourceProductionHeld:
		groups, err := r.store.OpenGroups(ctx)
		return len(groups[t.Repository]) == 0, stands("a plan is open on main of %s", t.Repository), err
	case kernel.SourceAlert:
		rows, err := r.store.CardAlerts(ctx, t.ID)
		if err != nil || len(rows) == 0 {
			return false, stands("its alert is not on record"), err
		}
		return !AlertFires(rows), stands("its alert fires, or is an event no resolve clears"), nil
	}
	return false, fmt.Sprintf("No code can check whether the cause of card %s is gone", cases.ShownName(t)), nil
}

// AlertFires reports whether the alert of a card whose series are rows
// (CardAlerts) still fires: a series that fires (FiringSince), or an event
// (eventLabel), which no resolve clears.
func AlertFires(rows []alerts.Alert) bool {
	return slices.ContainsFunc(rows, func(a alerts.Alert) bool {
		_, firing := FiringSince(a)
		return firing || a.Detail["event"] == true
	})
}

// FiringSince is the start alerts row a records, and whether it still
// fires: no resolve recorded at or after that start.
func FiringSince(a alerts.Alert) (time.Time, bool) {
	at, _ := a.Detail["starts_at"].(string)
	resolved, _ := a.Detail["resolved_at"].(string)
	start, err := time.Parse(time.RFC3339, at)
	return start, err == nil && resolved < at
}

// choiceRefusal says card t takes one of offers, with a note beside it; the
// project agent reads the calls that do it (choiceCalls).
func (r *ladder) choiceRefusal(ctx context.Context, t kernel.Task, c cases.Case, in ActInput, offers []cases.QuestionChoice) error {
	if in.Rung == 2 && in.CaseID != 0 {
		return agentRefused(r.choiceCalls(ctx, t, c, in, offers))
	}
	return ErrActRefused(fmt.Sprintf("answer card %s with one of its choices, with your note beside it: %s", cases.ShownName(t), choiceList(offers)))
}

// choiceList is each of offers by its label and its value.
func choiceList(offers []cases.QuestionChoice) string {
	choices := make([]string, 0, len(offers))
	for _, o := range offers {
		choices = append(choices, fmt.Sprintf("%s (%s)", o.Label, o.Value))
	}
	return strings.Join(choices, ", ")
}

// choiceCalls names the call that answers the case of in with those of
// offers rung 2 may take, and the one that brings the others to a human.
func (r *ladder) choiceCalls(ctx context.Context, t kernel.Task, c cases.Case, in ActInput, offers []cases.QuestionChoice) string {
	takes, humans := r.splitChoices(ctx, t, c, offers)
	if alertCard(t) {
		if live, all, err := r.choicesOn(ctx, t, c); err == nil {
			takes, humans = live, all
		}
	}
	say := fmt.Sprintf("the question of card %s takes one of its choices, and no action.", cases.ShownName(t))
	if len(takes) > 0 {
		say += fmt.Sprintf(" Call `answer` with `task_id` %s and `case_id` %d. Set `choice` to one of these values: %s. Put your note in `text`.", t.ID, in.CaseID, ChoiceValues(takes))
	}
	if len(humans) > 0 {
		say += fmt.Sprintf(" Only a human takes these: %s.", ChoiceValues(humans))
		if in.Chat {
			say += fmt.Sprintf(" To offer one, call `ask`. Set `tool` to `answer`, and in `args` set `task_id` to %s, `case_id` to %d and `choice` to its value. In the `choice` of `ask`, name the answer whose press runs it.", t.ID, in.CaseID)
		} else {
			say += fmt.Sprintf(" To recommend one, call `hand_up` with `case_id` %d and its value as the recommended `answer`.", in.CaseID)
		}
	}
	return say
}

// ChoiceValues is each of offers by its value, its label in brackets, as
// the project agent types it.
func ChoiceValues(offers []cases.QuestionChoice) string {
	choices := make([]string, 0, len(offers))
	for _, o := range offers {
		choices = append(choices, fmt.Sprintf("`%s` (%s)", o.Value, o.Label))
	}
	return strings.Join(choices, ", ")
}

// wordsRefusal is why free words alone answer no human card whose question
// offers choices: the answer is a choice, and a note rides with it.
func (r *ladder) wordsRefusal(ctx context.Context, t kernel.Task, c cases.Case, in ActInput) error {
	takes, humans, err := r.choicesOn(ctx, t, c)
	offers := slices.Concat(takes, humans)
	if err != nil || len(offers) == 0 {
		return err
	}
	return r.choiceRefusal(ctx, t, c, in, offers)
}

// endFreeze ends the provider freeze that holds the card through the
// retry switch's press on its freeze card card, a human's answer or the
// project agent's: refusal keeps the factory's own rungs from it.
func (r *ladder) endFreeze(ctx context.Context, card string, in ActInput) ([]cases.CaseAction, error) {
	if r.RetryFreeze == nil {
		return nil, errors.New("no retry switch is wired (Runner.RetryFreeze)")
	}
	err := r.RetryFreeze(ctx, card, in.By, cmp.Or(in.Via, kernel.ViaFactoryd))
	var no ErrNoFreeze
	if errors.As(err, &no) {
		return nil, ErrActRefused(no.Error())
	}
	if err != nil {
		return nil, err
	}
	return []cases.CaseAction{{Action: cases.ActRetry, Args: map[string]any{"freeze_card": card},
		Result: "Ended the provider freeze: its hold cleared, its freeze card closed, and its frozen cards call the provider again."}}, nil
}

// actOutside runs what in.Res does outside the run before the case ends:
// a retry of a frozen case ends its freeze (endFreeze), any other files
// the failed dependency again, or finishes a retry of it that stopped part
// way, and names the replacement of one retried already, or starts a
// failed plan's last step again;
// a replan sends the card to the planner, or a failed dependency's work to
// its plan's planner, which the card then waits on. It answers what ran,
// with its result.
func (r *ladder) actOutside(ctx context.Context, t kernel.Task, f cases.CaseFacts, in ActInput) ([]cases.CaseAction, error) {
	switch in.Res.Action {
	case cases.ActDeployNow:
		return r.deployNow(ctx, t, in)
	case cases.ActSalvage:
		return r.salvage(ctx, t, f, in)
	case cases.ActSuccessor:
		if t.Source == kernel.SourceStillRed {
			return r.repairMain(ctx, t, in)
		}
	case cases.ActRunCriteria:
		return r.askTestRun(ctx, t, in.By)
	case cases.ActDropPromise:
		return r.dropPromises(ctx, t, f, in)
	case cases.ActReturnTest:
		return r.returnTests(ctx, t, f, in)
	case cases.ActRetry:
		if cases.EndsFreeze(f, in.Res) && in.Rung >= 2 {
			return r.endFreeze(ctx, f.FreezeCard, in)
		}
		id, _ := in.Res.Args["task_id"].(string)
		if id == "" {
			i := slices.IndexFunc(f.Dependencies, func(d cases.DepFact) bool { return cases.RetryRefusal(d) == "" })
			if i < 0 {
				return nil, ErrActRefused("no failed dependency is open to a retry")
			}
			id = f.Dependencies[i].TaskID
		}
		old, _, err := r.Task(ctx, id)
		if err != nil {
			return nil, err
		}
		issue, err := r.RetryCard(ctx, id, in.By)
		var no ErrNoRetry
		if as, ok := cases.RetriedAs(f, id); errors.As(err, &no) && ok {
			return []cases.CaseAction{{Action: cases.ActRetry, Args: map[string]any{"task_id": id}, Result: fmt.Sprintf("%s was retried as %s already.", cases.ShownName(old), as)}}, nil
		}
		switch {
		case errors.As(err, &no) && old.Track == policy.TrackPlan:
			return nil, ErrActRefused(string(no))
		case err != nil:
			return nil, err
		case old.Track == policy.TrackPlan:
			return []cases.CaseAction{{Action: cases.ActRetry, Args: map[string]any{"task_id": id}, Result: fmt.Sprintf("Plan #%d starts its last step again.", old.IssueNumber)}}, nil
		}
		return []cases.CaseAction{{Action: cases.ActRetry, Args: map[string]any{"task_id": id, "replacement": issue},
			Result: fmt.Sprintf("Filed #%d in place of #%d.", issue, old.IssueNumber)}}, nil
	case cases.ActHandBack:
		said, err := r.replanPlan(ctx, gateresults.GroupOf(t), ReplanAsk{By: in.By, Comment: ReplanComment(in.Res.Note), Card: t.ID})
		if no := plans.ErrNoReplan(""); errors.As(err, &no) {
			return nil, ErrActRefused(string(no))
		}
		if err != nil {
			return nil, err
		}
		return []cases.CaseAction{{Action: cases.ActHandBack, Result: said}}, nil
	case cases.ActReplan:
		if id, _ := in.Res.Args["task_id"].(string); id != "" {
			return r.replanDependency(ctx, t, id)
		}
		offMain, _ := in.Res.Args["off_main"].(bool)
		said, err := r.Replan(ctx, t.ID, ReplanAsk{By: in.By, Comment: in.Res.Note, OffMain: offMain})
		if err != nil {
			return nil, err
		}
		return []cases.CaseAction{{Action: cases.ActReplan, Result: said}}, nil
	}
	return nil, nil
}

// repairMain files the new repair card that the answer on red main card t
// asks for, the answer's note its first line (RepairMain). Its refusals
// come back as Act's, the secrets of any other failure masked.
func (r *ladder) repairMain(ctx context.Context, t kernel.Task, in ActInput) ([]cases.CaseAction, error) {
	if r.RepairMain == nil {
		return nil, errors.New("no roller is wired to file a repair card")
	}
	card, err := r.RepairMain(ctx, t, in.Res.Note)
	var refused ErrActRefused
	switch {
	case errors.As(err, &refused):
		return nil, refused
	case err != nil:
		return nil, fmt.Errorf("the repair card of card %s was not filed: press again: %s", cases.ShownName(t), r.scrub(err.Error()))
	}
	return []cases.CaseAction{{Action: cases.ActSuccessor, Args: map[string]any{"successor": card.ID, "issue": card.IssueNumber},
		Result: fmt.Sprintf("Filed the repair card #%d. The merge queue stays paused until main is green.", card.IssueNumber)}}, nil
}

// ErrNotHeld refuses a Deploy now while no plan holds production.
var ErrNotHeld = errors.New("production is not held")

// ErrMainRed refuses a Deploy now while main's newest push run, of
// Commit, concluded failure or cancelled: nothing of it would go to
// production.
type ErrMainRed struct{ Commit string }

func (e ErrMainRed) Error() string {
	return "main's newest push run at commit " + textutil.ShortSHA(e.Commit) + " is red"
}

// deployNow releases held production of card t's repository for in.By: the
// agent decides for rung 2, the stored login for the human. Its refusals
// come back as Act's, the secrets of any other failure masked.
func (r *ladder) deployNow(ctx context.Context, t kernel.Task, in ActInput) ([]cases.CaseAction, error) {
	if r.DeployNow == nil {
		return nil, errors.New("no release keeper is wired to deploy")
	}
	decider := "member"
	if in.Rung == 2 {
		decider = "agent"
	}
	commit, err := r.DeployNow(ctx, t.Repository, in.By, cmp.Or(in.Via, kernel.ViaFactoryd), decider)
	var red ErrMainRed
	switch {
	case errors.Is(err, ErrNotHeld):
		return nil, ErrActRefused("production of " + t.Repository + " is not held: every merge goes to production on its own")
	case errors.As(err, &red):
		return nil, ErrActRefused(fmt.Sprintf("main of %s at commit %s is red: `deploy_now` waits for a green run on main", t.Repository, textutil.ShortSHA(red.Commit)))
	case err != nil:
		return nil, ErrActRefused("production of " + t.Repository + " could not be released: " + r.scrub(err.Error()))
	}
	return []cases.CaseAction{{Action: cases.ActDeployNow, Result: fmt.Sprintf("Deploy now: main of %s at commit %s goes to production. A merge after it waits for the open plans again.",
		t.Repository, textutil.ShortSHA(commit))}}, nil
}

// salvage ends card t's stuck run for in.By, in an order the heal pass cannot
// undo: it files the card's successor with its open findings and its digest,
// closes the card naming the successor (a final card is never started again),
// and terminates the run last. Each step is idempotent, so a press after a
// failed step goes on from it. A terminate that fails is no failure of the
// salvage: the card is closed, and the heal pass ends a run that outlives its
// final card.
func (r *ladder) salvage(ctx context.Context, t kernel.Task, f cases.CaseFacts, in ActInput) ([]cases.CaseAction, error) {
	id := activityio.SuccessorID(t.ID)
	if _, filed, err := r.store.Task(ctx, id); err != nil {
		return nil, err
	} else if !filed {
		d, err := r.CardDigest(ctx, t.ID)
		if err != nil {
			return nil, ErrActRefused(fmt.Sprintf("the card's digest could not be read, so nothing was filed: press again (%s)", r.scrub(err.Error())))
		}
		var lines []string
		for _, l := range strings.Split(strings.TrimSpace(d.Render()), "\n") {
			lines = append(lines, "digest: "+strings.TrimSpace(l))
		}
		ids := f.FindingOrder
		if len(ids) == 0 {
			ids = f.Findings
		}
		for _, fid := range ids {
			lines = append(lines, cmp.Or(f.FindingTexts[fid], fid))
		}
		for i, l := range lines {
			lines[i] = r.scrub(l)
		}
		packed, _ := activityio.PackCardLines(lines)
		if _, err := r.Successor(ctx, activityio.SuccessorInput{TaskID: t.ID, Findings: packed, PR: t.PRNumber}); err != nil {
			return nil, fmt.Errorf("the successor of card %s was not filed and the run goes on: press again: %s", cases.ShownName(t), r.scrub(err.Error()))
		}
	} else if _, err := r.Successor(ctx, activityio.SuccessorInput{TaskID: t.ID, PR: t.PRNumber}); err != nil {
		return nil, fmt.Errorf("the successor of card %s could not be completed: press again: %s", cases.ShownName(t), r.scrub(err.Error()))
	}
	succ, _, err := r.store.Task(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := r.Finish(ctx, t.ID, "closed", fmt.Sprintf("salvaged into #%d", succ.IssueNumber)); err != nil {
		return nil, fmt.Errorf("the successor #%d is filed, but card %s did not close and its run goes on: press again: %s", succ.IssueNumber, cases.ShownName(t), r.scrub(err.Error()))
	}
	if err := r.cfg.Workflows.Terminate(ctx, t.ID, "", "salvaged by "+in.By); err != nil {
		return []cases.CaseAction{{Action: cases.ActSalvage, Args: map[string]any{"successor": id, "issue": succ.IssueNumber},
			Result: fmt.Sprintf("Salvaged: the card %s is closed and #%d filed; the run did not end: %s. The heal pass ends it within %s.",
				cases.ShownName(t), succ.IssueNumber, r.scrub(err.Error()), r.cfg.Policy().WaitsOf(t.Repository).RunQuiet)}}, nil
	}
	return []cases.CaseAction{{Action: cases.ActSalvage, Args: map[string]any{"successor": id, "issue": succ.IssueNumber},
		Result: fmt.Sprintf("Salvaged: the run of card %s ended, and its successor #%d starts from main's tip.", cases.ShownName(t), succ.IssueNumber)}}, nil
}

// replanDependency sends failed dependency id of card t to its plan's
// planner (impasse) and answers what ran. It is refused when the card
// still waits on it after, as when its plan takes no replan.
func (r *ladder) replanDependency(ctx context.Context, t kernel.Task, id string) ([]cases.CaseAction, error) {
	dep, _, err := r.Task(ctx, id)
	if err != nil {
		return nil, err
	}
	if err := r.impasse(ctx, dep); err != nil {
		return nil, err
	}
	deps, err := r.store.OpenDependencies(ctx, t.ID)
	if err != nil {
		return nil, err
	}
	if slices.ContainsFunc(deps, func(d plans.Dependency) bool { return d.TaskID == id }) {
		return nil, ErrActRefused(fmt.Sprintf("the planner did not take the work of #%d, and card %s still waits on it: retry it or close the card", dep.IssueNumber, cases.ShownName(t)))
	}
	return []cases.CaseAction{{Action: cases.ActReplan, Args: map[string]any{"task_id": id},
		Result: fmt.Sprintf("Sent the work of #%d to its plan's planner.", dep.IssueNumber)}}, nil
}

// closeCard closes card t for in.By: its issue as factoryd's recorded
// close, which the webhook then ends the card on, with factoryd's comment
// unless the caller posts its own after the close, or with no issue a
// signal to its run. An ended card's close is closeEnded's. The close
// answer is recorded first (RecordCloseAnswer), so the end the close
// drives says why before Act writes the answer's rows; a close that fails
// deletes it, so no later close reads it.
func (r *ladder) closeCard(ctx context.Context, t kernel.Task, in ActInput, posted bool) (_ cases.CaseAction, err error) {
	answer, err := RecordCloseAnswer(ctx, r.store, t.ID, in.By, in.Res.Note)
	if err != nil {
		return cases.CaseAction{}, err
	}
	defer func() {
		if err == nil {
			return
		}
		if derr := r.store.DeleteIntakeEvent(context.WithoutCancel(ctx), answer); derr != nil {
			log.Printf("task %s: delete the close answer of %s's failed close: %v", t.ID, in.By, derr)
		}
	}()
	if kernel.Final(t.Status) {
		return r.closeEnded(ctx, t, in, posted)
	}
	if t.IssueNumber == 0 {
		if err := r.cfg.Workflows.Signal(ctx, t.ID, stepnames.SignalIssueClosed, activityio.TaskSignal{Author: in.By}); err != nil {
			return cases.CaseAction{}, err
		}
		return cases.CaseAction{Action: cases.ActClose, Result: fmt.Sprintf("Card %s was told to close.", t.ID)}, nil
	}
	comment := ""
	if !posted {
		comment = r.answerComment(t, in.By, in.Res, in.Res.Note, "")
	}
	if err := CloseIssueAsFactory(ctx, r.store, r.forgejo, t, comment); err != nil {
		return cases.CaseAction{}, err
	}
	return cases.CaseAction{Action: cases.ActClose, Result: fmt.Sprintf("Closed #%d.", t.IssueNumber)}, nil
}

// closeEnded closes what ended card t left open for in.By: its issue, when
// Forgejo reads it open, as the heal closes an unconfirmed close. It
// signals no run. The comment is the answer's record, as a live card's
// close posts it, or factoryd's own words for rung 0, and none when the
// caller posts its own. On an issue closed already a person's answer is
// posted alone.
func (r *ladder) closeEnded(ctx context.Context, t kernel.Task, in ActInput, posted bool) (cases.CaseAction, error) {
	if t.IssueNumber == 0 {
		return cases.CaseAction{Action: cases.ActClose, Result: fmt.Sprintf("Card %s has no issue to close.", cases.ShownName(t))}, nil
	}
	repo, err := kernel.SplitRepo(t.Repository)
	if err != nil {
		return cases.CaseAction{}, err
	}
	comment := ""
	switch {
	case posted:
	case in.By == kernel.FactoryDecider:
		comment = "This card ended " + t.Status + ", so its issue closes."
	default:
		comment = r.answerComment(t, in.By, in.Res, in.Res.Note, "")
	}
	closed, err := r.forgejo.IssueClosed(ctx, repo.Owner, repo.Name, t.IssueNumber)
	if err != nil {
		return cases.CaseAction{}, err
	}
	if !closed {
		if err := CloseIssueAsFactory(ctx, r.store, r.forgejo, t, comment); err != nil {
			return cases.CaseAction{}, err
		}
		return cases.CaseAction{Action: cases.ActClose, Result: fmt.Sprintf("Closed #%d.", t.IssueNumber)}, nil
	}
	if comment != "" && in.By != kernel.FactoryDecider {
		if _, err := r.forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, t.IssueNumber, comment); err != nil {
			return cases.CaseAction{}, err
		}
	}
	return cases.CaseAction{Action: cases.ActClose, Result: fmt.Sprintf("#%d was closed already.", t.IssueNumber)}, nil
}

// caseDraw is what in draws for card t on facts f, nil for nothing: the
// room it gives (Resolution.room), its raise of the spend limit, its
// starts and agent time and its money for the budget, with the card's
// draw bound and the pool its rung draws within. Its rows are pool draws
// of in's rung for case c, with the room asked, the estimate it was
// worked out by, and the head, the checks and, when the timeline was
// read, the findings they were weighed on (boughtNothing).
func (r *ladder) caseDraw(t kernel.Task, f cases.CaseFacts, c cases.Case, in ActInput, via string) *CaseDraw {
	room, ok := in.Res.GivenRoom(f)
	if !ok {
		return nil
	}
	v := r.cfg.Policy()
	_, project, _ := v.ProjectOf(t.Repository)
	detail := map[string]any{"pool": true, "rung": in.Rung, "case_id": c.ID, "head": f.Head, "checks": f.Checks,
		"room_sessions": room.N, "room_money": room.Money, "session_time_s": int64(room.Est.Time / time.Second),
		"session_eur": room.Est.EUR, "from_sessions": room.Est.FromSessions}
	if !slices.Contains(f.Partial, cases.PartialTimeline) {
		detail["findings"] = kernel.NonNil(f.Findings)
	}
	beside(detail, in.Detail)
	esc := v.EscalationOf(t.Repository)
	return &CaseDraw{Rung: in.Rung, Raise: room.Limit, Extend: policy.Draw{Sessions: room.Starts, AgentTime: room.AgentTime}, FundEUR: room.EUR,
		PolicyCeiling: CardCeiling(v.Document, project), CardBound: esc.CardDraw, Pool: esc.Pool, Below: cases.Below(f, room),
		Event: kernel.Event{Repository: t.Repository, TaskID: t.ID, IssueNumber: t.IssueNumber, Actor: in.By, Via: via, Detail: detail}}
}

// RecordGrant records grant d, which card taskID's run made itself on
// by's answer (a person's change request at the cap, or any writer's on a
// run from before versionAgentDraw), as by's draw against the pool: a row
// of rung 3, never refused, that raises nothing on the card's row
// (RunGrants). The project agent's change request draws on rung 2
// (AgentDraw). key is the grant's identity: a retry
// after the commit drops its row on it and writes nothing. Agent time a
// person's change request bought counts an extra_time intervention, once:
// with the row the draw wrote.
func (r *ladder) RecordGrant(ctx context.Context, taskID, by string, d policy.Draw, key string) error {
	t, wrote, err := r.grantDraw(ctx, taskID, 3, by, d, key)
	if err != nil {
		return err
	}
	if wrote && d.AgentTime > 0 && gateresults.IsPerson(by) {
		process, track := ProcessTrack(ctx, r.store, t)
		r.cfg.Metrics.Intervened(ctx, InterventionExtraTime, process, track)
	}
	return nil
}

// AuditDraw records grant d, which card taskID's run made itself on no
// writer's answer (the audit's gap verdict at a cap), as the factory's
// own draw against the pool: a row of rung 0, refused past the pool or
// the card's bound (draw-refused), that raises nothing on the card's row
// (RunGrants). key is the grant's identity: a retry after the commit
// drops its row on it and writes nothing.
func (r *ladder) AuditDraw(ctx context.Context, taskID string, d policy.Draw, key string) error {
	_, _, err := r.grantDraw(ctx, taskID, 0, kernel.FactoryDecider, d, key)
	return refusedDraw(err)
}

// AgentDraw records grant d, which card taskID's run made itself on the
// project agent's change request at the cap (by, which is no person), as
// rung 2's draw against the pool: refused past the pool (draw-refused),
// as rung 2's own extend through Act is, and raising nothing on the card's
// row (RunGrants). key is the grant's identity: a retry after the commit
// drops its row on it and writes nothing.
func (r *ladder) AgentDraw(ctx context.Context, taskID, by string, d policy.Draw, key string) error {
	_, _, err := r.grantDraw(ctx, taskID, 2, by, d, key)
	return refusedDraw(err)
}

// grantDraw draws grant d, which card taskID's run made itself, as by's
// draw on rung against the pool (DrawCard), keyed key, and answers the
// card and whether the draw wrote its row.
func (r *ladder) grantDraw(ctx context.Context, taskID string, rung int, by string, d policy.Draw, key string) (kernel.Task, bool, error) {
	t, _, err := r.Task(ctx, taskID)
	if err != nil {
		return t, false, err
	}
	v := r.cfg.Policy()
	_, project, _ := v.ProjectOf(t.Repository)
	esc := v.EscalationOf(t.Repository)
	wrote, err := r.store.DrawCard(ctx, t.ID, CaseDraw{Rung: rung, Extend: d, PolicyCeiling: CardCeiling(v.Document, project), CardBound: esc.CardDraw,
		Pool: esc.Pool, RunGrants: true, Event: kernel.Event{Repository: t.Repository, TaskID: t.ID, IssueNumber: t.IssueNumber, Actor: by, Via: kernel.ViaFactoryd,
			Detail: map[string]any{"pool": true, "rung": rung}, IdentityKey: key}})
	return t, wrote, err
}

// refusedDraw is a run's draw error as its activity answers it: a bound's
// refusal ends the activity's retries (draw-refused), for the run to take
// the grant back and ask a human.
func refusedDraw(err error) error {
	var refused *cases.DrawBoundError
	if errors.As(err, &refused) {
		return temporal.NewNonRetryableApplicationError(err.Error(), activityio.ErrDrawRefused, nil)
	}
	return err
}

// beside adds the keys of extra that detail does not hold.
func beside(detail, extra map[string]any) {
	for k, v := range extra {
		if _, set := detail[k]; !set {
			detail[k] = v
		}
	}
}

// drawActions are the steps of draw d that res makes: the raise of the
// spend limit, then the starts, the agent time and the money.
func drawActions(res cases.Resolution, d CaseDraw) []cases.CaseAction {
	var out []cases.CaseAction
	if d.Raise > 0 {
		out = append(out, cases.CaseAction{Action: res.Action, Args: res.Args, Room: res.Room, Result: fmt.Sprintf("Raised the spend limit by %s EUR.", textutil.EUR(d.Raise))})
	}
	if added := drawWords(d.Extend.Plus(policy.Draw{EUR: d.FundEUR})); added != "" {
		out = append(out, cases.CaseAction{Action: res.Action, Args: res.Args, Room: res.Room, Result: "Added " + added + "."})
	}
	return out
}

// drawWords says the parts of d that are not zero: "1 session and 1.00
// EUR".
func drawWords(d policy.Draw) string {
	var parts []string
	if d.Sessions != 0 {
		parts = append(parts, textutil.Plural(d.Sessions, "session", "sessions"))
	}
	if d.AgentTime != 0 {
		parts = append(parts, cases.MinutesWord(d.AgentTime)+" of agent time")
	}
	if d.EUR != 0 {
		parts = append(parts, fmt.Sprintf("%s EUR", textutil.EUR(d.EUR)))
	}
	return textutil.AndList(parts)
}

// answerComment is factoryd's record on t's issue of by's answer res: the
// action in words, and the note fenced below it.
func (r *ladder) answerComment(t kernel.Task, by string, res cases.Resolution, note, added string) string {
	body := fmt.Sprintf("%s answered with %s.", deciderLead(by), res.Sentence())
	if note = strings.TrimSpace(note); note != "" {
		body += "\n\n" + gateresults.Fenced(r.untrusted(t, note))
	}
	if added != "" {
		body += "\n\nThe factory added for the session:\n\n" + gateresults.Fenced(r.untrusted(t, added))
	}
	return body
}

// caseRef is case c of card as the reader of via takes it: the chat's
// tools answer by the id, so it keeps the id beside the words.
func caseRef(via, card string, c cases.Case) string {
	words := caseWords(card, c)
	if via == kernel.ViaChat {
		words += fmt.Sprintf(" (`case_id %d`)", c.ID)
	}
	return words
}

// actText is the line an answer res on card t's case c leaves the human
// or the chat, with what ran outside the run.
func actText(in ActInput, t kernel.Task, c cases.Case, res cases.Resolution, did []cases.CaseAction) string {
	var text string
	ref := caseRef(in.Via, cases.ShownName(t), c)
	switch {
	case c.ID == 0:
		text = fmt.Sprintf("Card %s took %s.", cases.ShownName(t), res.Sentence())
	case res.Action == cases.ActNote:
		text = fmt.Sprintf("The note is on %s, which stays open.", ref)
	case keepsOpen(c, t, res):
		text = fmt.Sprintf("%s took %s and stays open.", textutil.Capitalize(ref), res.Sentence())
	case res.Action == cases.ActWithdraw:
		text = fmt.Sprintf("%s is withdrawn.", textutil.Capitalize(ref))
	default:
		text = fmt.Sprintf("%s is resolved with %s.", textutil.Capitalize(ref), res.Sentence())
	}
	for _, a := range did {
		if slices.Contains(outsideActions, a.Action) {
			text += " " + a.Result
		}
	}
	return text
}

// heldText is the result of rung 2's answer in on card t's case c, on
// facts f, of an action that cannot be undone, which came with Hold:
// nothing is done yet; what it does, as its result after the act words it
// where code knows that before acting (ahead), else the effect line of the
// action's answer on the case's face; that it cannot be undone; the call
// that does it; and the case's other answers. held is false for an answer
// that would act on nothing, which runs.
func (r *ladder) heldText(ctx context.Context, t kernel.Task, c cases.Case, f cases.CaseFacts, in ActInput) (text string, held bool, err error) {
	res := in.Res
	will, held, err := r.ahead(ctx, t, f, in)
	if err != nil || !held {
		return "", false, err
	}
	if will == "" {
		will = faceEffect(c, cases.Facts{CaseFacts: f, Card: t, Case: c}, res.Action)
	}
	ref := "card " + cases.ShownName(t)
	if c.ID != 0 {
		ref = caseRef(in.Via, cases.ShownName(t), c)
	}
	text = fmt.Sprintf("Nothing is done yet. Answering %s with `%s` does this: %s It cannot be undone. To do it, send this `answer` again with `confirm: true`.",
		ref, res.Action, will)
	var others []string
	for _, a := range Offered(f, in.Rung) {
		if a.Name != res.Action {
			others = append(others, "`"+a.Name+"`")
		}
	}
	if len(others) > 0 {
		text += " If you meant another outcome, the case's other answers are " + textutil.AndList(others) + "."
	}
	return text, true, nil
}

// faceEffect is the effect line of action's answer on case c's face on
// facts f, the variant the case offers, else of the action's own row. A
// choice's answer is the human card's value, which no action answers.
func faceEffect(c cases.Case, f cases.Facts, action string) string {
	if c.ID != 0 {
		face := FaceOf(c, f)
		for _, a := range slices.Concat(face.Answers, face.Over, face.More) {
			if a.Action == action && a.Value == "" {
				return a.Effect
			}
		}
	}
	a, _ := cases.AnswerOf(action)
	return a.Effect
}

// ahead is what in's action on card t with facts f does, as its result
// after the act words it, worked out before acting: the replan of a plan or
// of a plan's card names the plan and the cards it stops, a drop the extra
// promises it takes off; "" for any other answer. acts is false for a drop
// that would take nothing.
func (r *ladder) ahead(ctx context.Context, t kernel.Task, f cases.CaseFacts, in ActInput) (will string, acts bool, err error) {
	switch in.Res.Action {
	case cases.ActReplan:
		if id, _ := in.Res.Args["task_id"].(string); id != "" {
			return "", true, nil
		}
		will, err = r.replanAhead(ctx, t, ReplanAsk{By: in.By})
		return will, true, err
	case cases.ActDropPromise:
		return r.dropAhead(ctx, t, f, in)
	}
	return "", true, nil
}

// AgentName is ShownName as an agent reads it: the task id, which its
// tools take, stands after the title of a card with no issue.
func AgentName(t kernel.Task) string {
	name := cases.ShownName(t)
	if t.IssueNumber != 0 || name == t.ID {
		return name
	}
	return name + " (" + t.ID + ")"
}

// CardLink is how a console link names card id after #card=: its
// project's name and its issue number, "code/2442", else its task id.
func CardLink(project, id string, issue int64) string {
	if project == "" || issue <= 0 {
		return id
	}
	return fmt.Sprintf("%s/%d", project, issue)
}

// ForAgent is refusal why of card t as an agent reads it: the card's name
// with its task id (AgentName).
func ForAgent(why string, t kernel.Task) string {
	return strings.Replace(why, cases.ShownName(t), AgentName(t), 1)
}

// AnswersByOffers reports whether the face of case c stores table offers:
// not a human card's, whose question's choices answer it, and not a merge's
// or a plan's criteria, whose approval card is their face, nor a monitor's
// flag.
func AnswersByOffers(c cases.Case) bool {
	k := c.Kind
	return !cases.ChoiceKind(k) && k != casekinds.CaseMergeApproval && k != casekinds.CasePlanCriteria && k != casekinds.CaseMonitorFlag &&
		k != casekinds.CasePlanQuestion && k != casekinds.CasePlanConfirmation
}

// LiveDependents counts the cards of deps that have not ended.
func LiveDependents(deps []plans.Dependency) int {
	n := 0
	for _, d := range deps {
		if !kernel.Final(d.Status) {
			n++
		}
	}
	return n
}

// OffMainReplanRefusal is the rule for a replan that takes the plan's merged
// work off main: only the human takes it, at every level, as a confirmation
// of a revision that takes work off main is only the human's. "" for rung 3.
func OffMainReplanRefusal(rung int, caseWake bool) string {
	if rung == 3 {
		return ""
	}
	why := "A replan that takes merged work off main is the human's, made with the off-main box of the card's Send back to the planner."
	if rung == 2 {
		why += plans.AgentStep(caseWake)
	}
	return why
}

// RevisionTakesOffMain says revision n of plan taskID names merged cards to
// take off main. A revision that cannot be read counts as one that does.
func RevisionTakesOffMain(ctx context.Context, s planRevisions, taskID string, n int) (bool, error) {
	rev, ok, err := s.PlanRevision(ctx, taskID, n)
	if err != nil || !ok {
		return true, err
	}
	var p plans.Plan
	if err := json.Unmarshal(rev.Plan, &p); err != nil {
		return true, fmt.Errorf("revision %d of %s: %w", n, taskID, err)
	}
	return len(p.TakeOffMain) > 0, nil
}
