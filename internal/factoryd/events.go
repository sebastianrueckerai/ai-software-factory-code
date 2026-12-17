package factoryd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// RecordEvent appends event with detail to taskID's timeline as one line
// of step event and writes the same event as a row of events, via
// factoryd; a nil tl records nothing. A failed append is logged: an event
// never fails the step it records.
func (tl *Timeline) RecordEvent(ctx context.Context, taskID, event string, detail map[string]any) {
	if tl == nil {
		return
	}
	entry := map[string]any{"event": event}
	maps.Copy(entry, detail)
	if err := tl.Append(ctx, taskID, alerts.StepEvent, entry); err != nil {
		log.Printf("task %s: event %s: %v", taskID, event, err)
	}
	tl.RecordRow(ctx, taskID, event, kernel.FactoryDecider, kernel.ViaFactoryd, detail)
}

// hasEvent tells whether taskID's timeline holds event on a line that
// holds every value of match; a nil match takes any line of the event. An
// unreadable timeline reads as no.
func (tl *Timeline) hasEvent(ctx context.Context, taskID, event string, match map[string]string) bool {
	body, err := tl.Objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl")
	if err != nil {
		return false
	}
	for _, line := range bytes.Split(body, []byte("\n")) {
		var e map[string]any
		if json.Unmarshal(line, &e) != nil || e["step"] != alerts.StepEvent || e["event"] != event {
			continue
		}
		held := true
		for k, v := range match {
			held = held && e[k] == v
		}
		if held {
			return true
		}
	}
	return false
}

// RecordRow writes event as an events row: the task's repository and issue
// come from its row, and actor and via say who did it and how it reached
// the factory (factoryd's own events pass FactoryDecider and ViaFactoryd,
// intake an answer's author and ViaWebhook). A Timeline with no recorder or
// store, or a task that cannot be read, leaves no row (logged).
func (tl *Timeline) RecordRow(ctx context.Context, taskID, event, actor, via string, detail map[string]any) {
	if err := tl.WriteRow(ctx, taskID, event, actor, via, detail); err != nil {
		log.Printf("task %s: %v", taskID, err)
	}
}

// WriteRow is RecordRow that answers its failure, for a row that is a
// record of record: the question_asked row of an ask, which a card in
// waiting-human cannot lack.
func (tl *Timeline) WriteRow(ctx context.Context, taskID, event, actor, via string, detail map[string]any) error {
	if tl == nil || tl.Events == nil || tl.Store == nil {
		return nil
	}
	t, ok, err := tl.Store.Task(ctx, taskID)
	if err != nil {
		return fmt.Errorf("event %s: the task: %w", event, err)
	}
	if !ok {
		return fmt.Errorf("event %s: no such task", event)
	}
	e := kernel.Event{Repository: t.Repository, TaskID: t.ID, IssueNumber: t.IssueNumber, Kind: event,
		Actor: actor, Via: via, Detail: detail}
	if _, err := tl.Events.Record(ctx, e); err != nil {
		return fmt.Errorf("event %s: the row: %w", event, err)
	}
	return nil
}

// WithdrawAsk closes the live ask of card t for the reason sentence gives
// (the factory's own card, whose cause is gone), as the one row the events
// writer ends the case by; said holds the moments the reason names. A card
// with no live ask, or a Timeline with no store, writes none: a second pass
// after a failed close finds the case ended and writes no second row.
func (tl *Timeline) WithdrawAsk(ctx context.Context, t kernel.Task, sentence string, said kernel.Moments) error {
	if tl == nil || tl.Events == nil || tl.Store == nil {
		return nil
	}
	c, err := tl.Store.NewestAskCase(ctx, t.ID)
	if err != nil {
		return fmt.Errorf("withdraw the ask of card %s: %w", t.ID, err)
	}
	if c.ID == 0 {
		return nil
	}
	return tl.WriteRow(ctx, t.ID, kernel.EventQuestionWithdrawn, kernel.FactoryDecider, kernel.ViaFactoryd, cases.WithdrawnRow(c, clause(cases.CloseBodyReason(sentence)), said))
}

// clause is sentence as a reason runs on after "because": its first letter
// in lower case, unless an initialism such as "CI" starts it, and no full
// stop at its end.
func clause(sentence string) string {
	sentence = strings.TrimSuffix(strings.TrimSpace(sentence), ".")
	if sentence == "" {
		return ""
	}
	r, n := utf8.DecodeRuneInString(sentence)
	if next, _ := utf8.DecodeRuneInString(sentence[n:]); unicode.IsUpper(next) {
		return sentence
	}
	return string(unicode.ToLower(r)) + sentence[n:]
}

// RecordProjectRow writes e as a project's own events row, which no task
// carries — an outside push to a document repository (the 2026-10-15
// plan, item 6). e's repository, actor and via stand as given; a Timeline
// with no recorder writes none (a failure is logged).
func (tl *Timeline) RecordProjectRow(ctx context.Context, e kernel.Event) {
	if tl == nil || tl.Events == nil {
		return
	}
	if _, err := tl.Events.Record(ctx, e); err != nil {
		log.Printf("event %s: the row: %v", e.Kind, err)
	}
}

// RecordFact writes a fact payload's row (the metrics contracts): its
// IdentityKey makes it one row per fact, whichever retry records it
// first. A failed write is logged — a fact never fails the decision it
// records, and the decision is never retried for the fact's sake.
func (tl *Timeline) RecordFact(ctx context.Context, e kernel.Event) {
	if tl == nil || tl.Events == nil {
		return
	}
	if _, err := tl.Events.Record(ctx, e); err != nil {
		log.Printf("task %s: event %s: the fact row: %v", e.TaskID, e.Kind, err)
	}
}

// allDoneMu holds taskEnded's check and record of all_children_done
// together: the last two cards ending side by side both find every card
// done (one factoryd replica).
var allDoneMu sync.Mutex

// ReasonCardGone opens the closing reason of a report task the factory
// ended because its card was gone.
const ReasonCardGone = "its card is gone: "

// cardGone tells why report task c's card is gone, "" while it is not:
// closed, or failed for a screening, whose gate belongs to the card's
// run. A failed plan keeps its prover, which a replan of the
// plan takes up again, and a done plan's prover still writes its proofs.
func cardGone(ctx context.Context, store Store, c kernel.Task) (string, error) {
	parent, ok, err := store.Task(ctx, c.Parent)
	switch {
	case err != nil:
		return "", err
	case !ok:
		return ReasonCardGone + c.Parent + " is not there", nil
	case parent.Status == "closed" || parent.Status == "failed" && c.Source != kernel.SourceProver:
		return ReasonCardGone + cases.ShownName(parent) + " ended " + parent.Status, nil
	}
	return "", nil
}

// taskEnded records task t's end in state final, with why when one is
// told (a failure's reason as its issue comment carries it, which its
// poke tells), and on each card a hold keeps until t that a failed or
// closed t strands, ends the run of a routine's card and wakes the cards
// waiting on it (wf nil wakes none). When t is the last of a plan's cards
// to turn done, a card cut into a successor done through it, and the
// plan's newest revision leaves no part to a later round, the plan records
// all_children_done and its issue says so.
func taskEnded(ctx context.Context, tl *Timeline, store Store, forgejo *forge.Forgejo, wf Workflows, t kernel.Task, final, why string) {
	detail := map[string]any{"state": final}
	if why != "" {
		detail["reason"] = why
	}
	tl.RecordEvent(ctx, t.ID, kernel.EventTaskEnded, detail)
	if final == "failed" || final == "closed" {
		strandedHolds(ctx, tl, store, t, final)
	}
	if t.Source == kernel.SourceRoutine {
		endRoutineRun(ctx, store, t, final)
	}
	signalDependents(ctx, store, wf, t.ID)
	// the freed slot goes to the oldest queued card of the same project
	pullQueued(ctx, store, wf, t.Repository)
	if !kernel.IsPlanCard(t) || final != "done" {
		return
	}
	allDoneMu.Lock()
	defer allDoneMu.Unlock()
	if tl != nil {
		if b, err := tl.Objects.Get(ctx, "sessions/"+t.Parent+"/timeline.jsonl"); err != nil || bytes.Contains(b, []byte(`"event":"`+kernel.EventAllChildrenDone+`"`)) {
			if err != nil {
				log.Printf("task %s: timeline of plan %s: %v", t.ID, t.Parent, err)
			}
			return
		}
	}
	cards, err := PlanWaits(ctx, store, t.Parent)
	if err != nil {
		log.Printf("task %s: the cards of plan %s: %v", t.ID, t.Parent, err)
		return
	}
	if len(cards) == 0 || slices.ContainsFunc(cards, func(c kernel.Task) bool { return c.Status != "done" }) {
		return
	}
	switch later, err := leavesRounds(ctx, store, t.Parent); {
	case err != nil:
		log.Printf("task %s: the newest revision of plan %s: %v", t.ID, t.Parent, err)
		return
	case later:
		return
	}
	tl.RecordEvent(ctx, t.Parent, kernel.EventAllChildrenDone, map[string]any{"cards": len(cards)})
	plan, ok, err := store.Task(ctx, t.Parent)
	if err != nil || !ok || plan.IssueNumber == 0 {
		log.Printf("task %s: plan %s has no issue to tell (%v)", t.ID, t.Parent, err)
		return
	}
	repo, err := kernel.SplitRepo(plan.Repository)
	if err == nil {
		_, err = forgejo.CreateIssueComment(ctx, repo.Owner, repo.Name, plan.IssueNumber, fmt.Sprintf("All %d cards of this plan are done.", len(cards)))
	}
	if err != nil {
		log.Printf("task %s: comment all_children_done on plan %s: %v", t.ID, t.Parent, err)
	}
}

// endRoutineRun ends the run that filed routine card t, which ended in
// state final: the state is the run's outcome, the card's spend its cost.
// A failure is logged, as taskEnded's are.
func endRoutineRun(ctx context.Context, store Store, t kernel.Task, final string) {
	run, ok, err := store.RoutineRunOfTask(ctx, t.ID)
	if err == nil && ok {
		err = store.EndRoutineRun(ctx, run.Project, run.Routine, run.Run, final, run.Note, t.ID, t.IssueNumber, t.SpentEUR)
	}
	if err != nil {
		log.Printf("task %s: the run of its routine: %v", t.ID, err)
	}
}
