package factoryd

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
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

// CardCreated records the filing of card t once, an agent card only when
// the work bound holds it: bot filed it where t names no author, and a
// delegated card always. The filing records it, and for a filing that died
// after the row the next run on the card does: an agent card's own
// (EnsureIssue), a human card's face (fileFace) or the pass that keeps it.
func (tl *Timeline) CardCreated(ctx context.Context, t kernel.Task, bot string) {
	if tl == nil || t.Kind != "human" && plans.IsUnbound(t) {
		return
	}
	detail := map[string]any{"by": cmp.Or(t.Author, bot), "issue": t.IssueNumber, "budget_eur": t.BudgetEUR}
	if t.Kind != "human" {
		detail["track"] = t.Track
	}
	if t.Source == kernel.SourceDelegate {
		detail["by"], detail["parent"] = bot, t.Parent
	}
	entry := map[string]any{"event": kernel.EventCardCreated}
	maps.Copy(entry, detail)
	tl.AppendNew(ctx, t.ID, alerts.StepEvent, entry, "event")
	if tl.Store == nil {
		return
	}
	switch have, err := tl.Store.TaskEventsOfKind(ctx, t.ID, kernel.EventCardCreated, 1); {
	case err != nil:
		log.Printf("task %s: event %s: %v", t.ID, kernel.EventCardCreated, err)
	case len(have) == 0:
		tl.RecordRow(ctx, t.ID, kernel.EventCardCreated, kernel.FactoryDecider, kernel.ViaFactoryd, detail)
	}
}

// hasEvent tells whether taskID's timeline holds event on a line that
// holds every value of match; a nil match takes any line of the event. A
// task with no timeline yet holds none; a timeline that cannot be read is
// the error.
func (tl *Timeline) hasEvent(ctx context.Context, taskID, event string, match map[string]string) (bool, error) {
	body, err := tl.Objects.Get(ctx, "sessions/"+taskID+"/timeline.jsonl")
	if errors.Is(err, kernel.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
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
			return true, nil
		}
	}
	return false, nil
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
	return tl.WriteRow(ctx, t.ID, kernel.EventQuestionWithdrawn, kernel.FactoryDecider, kernel.ViaFactoryd, cases.WithdrawnRow(c, Clause(cases.CloseBodyReason(sentence)), said))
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
