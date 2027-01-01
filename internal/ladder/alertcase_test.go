package ladder_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/monitor"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

const nodeGone = "A node is not ready or gone"

// alertCase files the human card of an alert of rule that fires since an hour
// ago and climbs its case to rung 2, as the case-wake pass does.
func alertCase(w *world, m *monitor.Monitor, rule string) (kernel.Task, cases.Case) {
	w.t.Helper()
	ctx := w.t.Context()
	w.repo()
	start := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	t, err := factoryd.EscalateToHuman(ctx, w.pg, w.f, kernel.Repo{Owner: "demo-app", Name: "demo-app"},
		cases.HumanQuestion{Ask: "SigNoz fires the alert on demo", Why: "It may point at a fault.", Info: "value=1", Happened: "It has fired for an hour.", Choices: factoryd.HumanDoneChoices},
		"factoryd", kernel.Task{Source: kernel.SourceAlert})
	if err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.pg.InsertAlert(ctx, alerts.Alert{Kind: alerts.AlertSigNoz, Source: rule, TaskID: t.ID, Fingerprint: "fp-" + t.ID, Detail: map[string]any{"starts_at": alerts.Stamp(start)}}); err != nil {
		w.t.Fatal(err)
	}
	if err := w.pg.StartFiring(ctx, alerts.Firing{Repository: demoRepo, Rule: rule, Fingerprint: "fp-" + t.ID, StartedAt: start}); err != nil {
		w.t.Fatal(err)
	}
	if err := m.WakeCases(ctx); err != nil {
		w.t.Fatal(err)
	}
	c := w.openCases(t.ID)[0]
	if c.OwnerRung != 2 {
		w.t.Fatalf("the case is at rung %d, want rung 2", c.OwnerRung)
	}
	return t, c
}

// alertTakes are the values of the choices rung 2 may take on case id.
func alertTakes(w *world, id int64) []string {
	w.t.Helper()
	takes, _, err := w.r.RungTwoChoices(w.t.Context(), id)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for _, o := range takes {
		out = append(out, o.Value)
	}
	return out
}

func agentAnswers(t kernel.Task, c cases.Case, choice, note string) factoryd.ActInput {
	return factoryd.ActInput{TaskID: t.ID, CaseID: c.ID, By: kernel.ChatUser, Via: kernel.ViaChat, Rung: 2, Res: cases.Resolution{Action: choice, Note: note},
		Work: func(context.Context) (int64, error) { return 0, nil }}
}

// dueNow makes case id's wake due and runs the case-wake pass.
func dueNow(w *world, m *monitor.Monitor, id int64) cases.Case {
	w.t.Helper()
	w.exec(`UPDATE cases SET next_wake_at = now() - interval '1 second' WHERE id = $1`, id)
	if err := m.WakeCases(w.t.Context()); err != nil {
		w.t.Fatal(err)
	}
	return w.caseByID(id)
}

// The project agent waits once on a firing: the case sleeps for the rule's 15
// minutes with no rung and out of a human's sight, and comes back to the agent
// without the wait, which is refused then. A card filed again for the same
// firing offers no wait either.
func TestTheProjectAgentWaitsOnceOnAFiring(t *testing.T) {
	w := newWorld(t)
	m := w.monitor()
	card, c := alertCase(w, m, nodeGone)
	if got, want := alertTakes(w, c.ID), []string{"go", "wait"}; !slices.Equal(got, want) {
		t.Fatalf("the choices %q, want %q", got, want)
	}
	before := time.Now()
	res := w.act(agentAnswers(card, c, cases.AnswerWait, "The node boots, its kubelet answers."))
	c = w.caseByID(c.ID)
	if !res.Slept || c.Status != cases.CaseOpen || c.OwnerRung != 0 || c.NextWakeAt == nil || c.NextWakeAt.Before(before.Add(15*time.Minute-time.Second)) || c.NextWakeAt.After(time.Now().Add(15*time.Minute)) {
		t.Fatalf("after the wait the case is %s at rung %d, wake %v; want it asleep for 15 minutes", c.Status, c.OwnerRung, c.NextWakeAt)
	}
	if got := w.taskNow(card.ID); got.Status != "waiting-agent" {
		t.Fatalf("the card is %s, want it out of a human's sight", got.Status)
	}
	c = dueNow(w, m, c.ID)
	if c.OwnerRung != 2 || c.Status != cases.CaseOpen {
		t.Fatalf("after the wait the case is %s at rung %d, want it at the project agent again", c.Status, c.OwnerRung)
	}
	if got, want := alertTakes(w, c.ID), []string{"go"}; !slices.Equal(got, want) {
		t.Fatalf("the choices after the wait %q, want %q", got, want)
	}
	_, err := w.r.Act(t.Context(), agentAnswers(card, c, cases.AnswerWait, "Once more."))
	if want := "`wait` is not among the choices of this case: `go`. Take one of them, or call `hand_up`."; err == nil || err.Error() != want {
		t.Fatalf("the second wait: %v\nwant %s", err, want)
	}
	// a later firing of the card's alert is a new one, and the card had its wait
	if err := w.pg.StartFiring(t.Context(), alerts.Firing{Repository: demoRepo, Rule: nodeGone, Fingerprint: "fp-" + card.ID, StartedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got, want := alertTakes(w, c.ID), []string{"go"}; !slices.Equal(got, want) {
		t.Fatalf("the choices on a later firing %q, want %q", got, want)
	}
	w.exec(`DELETE FROM alert_firings WHERE waited_at IS NULL`)
	w.exec(`UPDATE alert_firings SET ended_at = NULL`)
	statement, err := w.r.RungTwoStatement(t.Context(), c.ID, w.pg)
	want := fmt.Sprintf("A case is one question about a card. Case %d asks what to do about the alert of this card. An alert says that a measured value left its bounds or that a job failed. "+
		"The factory closes the card by itself when the alert clears. That has not happened yet.\n\nChoices:\n- `go`: a change in demo-app/demo-app\n\nFind the cause. Then pass it to an open card or to an agent, or hand it up.\n", c.ID)
	if err != nil || !strings.Contains(statement, want) || !factoryd.StatementEnds(statement) {
		t.Fatalf("the statement, %v:\n%s\nwant it to hold:\n%s", err, statement, want)
	}

	// the next card of the same firing
	w.exec(`UPDATE cases SET status = 'withdrawn', resolved_at = now() WHERE id = $1`, c.ID)
	w.setStatus(card.ID, "closed")
	again, err := factoryd.EscalateToHuman(t.Context(), w.pg, w.f, kernel.Repo{Owner: "demo-app", Name: "demo-app"},
		cases.HumanQuestion{Ask: "SigNoz fires the alert on demo", Why: "It may point at a fault.", Info: "value=1", Choices: factoryd.HumanDoneChoices}, "factoryd", kernel.Task{Source: kernel.SourceAlert})
	if err != nil {
		t.Fatal(err)
	}
	w.exec(`INSERT INTO alerts (kind, source, task_id, fingerprint, detail) SELECT kind, source, $2, fingerprint, detail FROM alerts WHERE task_id = $1`, card.ID, again.ID)
	if got := alertTakes(w, w.openCases(again.ID)[0].ID); slices.Contains(got, cases.AnswerWait) {
		t.Fatalf("the next card of the firing offers %q, want no second wait", got)
	}
}

// Only the rules with a wait offer it.
func TestARuleWithoutAWaitOffersNone(t *testing.T) {
	w := newWorld(t)
	_, c := alertCase(w, w.monitor(), "HelmRelease signoz not settled")
	if got := alertTakes(w, c.ID); slices.Contains(got, cases.AnswerWait) {
		t.Fatalf("the choices %q, want no wait", got)
	}
}

// A human's "I did it" on an alert that can clear hides the card for the rule's
// wait. The alert still fires then, so the card comes back to the human, and not
// to the project agent, with what happened. "Not now" leaves it where it is, and
// the end of the card needs words while the alert fires.
func TestAHumansAnswersOnAnAlertThatFires(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	m := w.monitor()
	card, c := alertCase(w, m, nodeGone)
	if _, err := w.r.HandUpRung2(ctx, card.ID, c.ID, "The node's disk is full.", factoryd.RungTwoRecommendation{}, nil); err != nil {
		t.Fatal(err)
	}
	human := func(choice, note string) (factoryd.ActResult, error) {
		return w.r.Act(ctx, factoryd.ActInput{TaskID: card.ID, CaseID: c.ID, By: "alice", Via: kernel.ViaButton, Rung: 3, Res: cases.Resolution{Action: choice, Note: note}})
	}
	c = w.caseByID(c.ID)
	if c.Status != cases.CaseAtHuman {
		t.Fatalf("the case is %s, want it at the human", c.Status)
	}
	if got := offersOf(lastFaceOf(w, c)); !slices.Equal(got, []string{"choice:go", "choice:done", "choice:park", "choice:close"}) {
		t.Fatalf("the face offers %q, want go, done, park and close", got)
	}
	_, err := human(cases.ActClose, "")
	var refused factoryd.ErrActRefused
	if !errors.As(err, &refused) || !strings.HasPrefix(err.Error(), "The alert still fires, so the end of this card needs your reason.") {
		t.Fatalf("the end without words: %v, want it refused", err)
	}
	if _, err := human(cases.AnswerPark, ""); err != nil {
		t.Fatal(err)
	}
	if got := w.caseByID(c.ID); got.Status != cases.CaseAtHuman || w.taskNow(card.ID).Status != "waiting-human" {
		t.Fatalf("after Not now the case is %s, the card %s; want both at the human", got.Status, w.taskNow(card.ID).Status)
	}
	if res, err := human(cases.AnswerDone, "I did it"); err != nil || !res.Slept || w.taskNow(card.ID).Status != "waiting-agent" {
		t.Fatalf("I did it: %+v, %v, the card %s; want it asleep", res, err, w.taskNow(card.ID).Status)
	}
	climbs := len(w.eventRows(kernel.EventCaseClimbed))
	c = dueNow(w, m, c.ID)
	if c.Status != cases.CaseAtHuman || w.taskNow(card.ID).Status != "waiting-human" || len(w.eventRows(kernel.EventCaseClimbed)) != climbs {
		t.Fatalf("after the wait the case is %s, the card %s; want both at the human again with no climb to the agent", c.Status, w.taskNow(card.ID).Status)
	}
	if happened, _ := c.Facts["happened"].(string); happened != "It has fired for an hour. A human said that the work is done, and the alert still fires." {
		t.Errorf("the card's story %q, want it to say that the alert outlived the work", happened)
	}
}

// lastFaceOf is the face of c's last question row: the card's first one is
// written before the alert's row stands on it.
func lastFaceOf(w *world, c cases.Case) map[string]any {
	w.t.Helper()
	rows := slices.DeleteFunc(w.eventRows(kernel.EventQuestionAsked), func(e map[string]any) bool { return e["case_id"] != float64(c.ID) })
	if len(rows) == 0 {
		w.t.Fatalf("case %d holds no question row", c.ID)
	}
	return rows[len(rows)-1]
}

// offersOf are the values that ask's stored face offers.
func offersOf(ask map[string]any) []string {
	var out []string
	rows, _ := ask["offers"].([]any)
	for _, o := range rows {
		v, _ := o.(map[string]any)["value"].(string)
		out = append(out, v)
	}
	return out
}

// An alert's case offers the open cards that work on a fault, and none that a
// human put off. Joining one moves the alert's row there. Once the card ended,
// the choice is refused with what is left.
func TestAnAlertJoinsAnOpenCardOfTheSameCause(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	m := w.monitor()
	w.task("t-fix", "running", func(k *kernel.Task) {
		k.Source, k.IssueNumber, k.Objective = kernel.SourceAlert, 901, "Repair the disk"
	})
	w.task("t-ended", "running", func(k *kernel.Task) { k.Source, k.IssueNumber, k.Objective = kernel.SourceMainFix, 902, "Repair main" })
	w.task("t-parked", "waiting-human", func(k *kernel.Task) { k.Kind, k.Source, k.IssueNumber = "human", kernel.SourceAlert, 903 })
	parked := w.humanCase("t-parked", "human_card", "A disk fills")
	if _, err := w.pg.AppendCaseStep(ctx, cases.CaseStep{CaseID: parked.ID, Rung: 3, Actor: "alice", Decision: cases.AnswerPark, Outcome: cases.StepResolved}); err != nil {
		t.Fatal(err)
	}
	w.task("t-work", "running", func(k *kernel.Task) { k.IssueNumber = 904 })
	card, c := alertCase(w, m, nodeGone)
	got := alertTakes(w, c.ID)
	slices.Sort(got)
	if want := []string{"go", "same:t-ended", "same:t-fix", "wait"}; !slices.Equal(got, want) {
		t.Fatalf("the choices %q, want %q", got, want)
	}
	w.setStatus("t-ended", "done")
	w.exec(`UPDATE tasks SET finished_at = '2026-12-22T14:00:00Z' WHERE id = 't-ended'`)
	_, err := w.r.Act(ctx, agentAnswers(card, c, "same:t-ended", "The same disk."))
	if want := "Card #902 ended at 2026-12-22 14:00 UTC. Take another choice: `same:t-fix`, `go`, `wait`. Or call `hand_up`."; err == nil || err.Error() != want {
		t.Fatalf("a join to an ended card: %v\nwant %s", err, want)
	}
	w.act(agentAnswers(card, c, "same:t-fix", "The same disk."))
	row, ok, err := w.pg.AlertByFingerprint(ctx, alerts.AlertSigNoz, "fp-"+card.ID)
	if err != nil || !ok || row.TaskID != "t-fix" || row.Verdict != alerts.VerdictSameCause || row.Detail["same_as"] != "t-fix" || row.Detail["issue"] != float64(901) {
		t.Fatalf("the alert %+v, %v; want it on t-fix as the same cause", row, err)
	}
	if c := w.caseByID(c.ID); c.Status != cases.CaseResolved {
		t.Fatalf("the case is %s, want it resolved by the join", c.Status)
	}
}

// The agent's go needs its words, and no file that the policy closes to agents.
func TestAGoNeedsWordsAndOpenFiles(t *testing.T) {
	w := newWorld(t)
	card, c := alertCase(w, w.monitor(), nodeGone)
	goes := func(note, files string) error {
		in := agentAnswers(card, c, cases.AnswerGo, note)
		in.Res.Args = map[string]any{"files": files}
		_, err := w.r.Act(t.Context(), in)
		return err
	}
	for _, tc := range []struct{ note, files, want string }{
		{"", "open/a.yaml", "`text` is empty. Write the cause and the change, then call `answer` again."},
		{"Raise the bound.", "open/a.yaml\n.forgejo/workflows/ci.yml", "File .forgejo/workflows/ci.yml is closed to agents. Call `hand_up` with the cause and the change."},
	} {
		if err := goes(tc.note, tc.files); err == nil || err.Error() != tc.want {
			t.Errorf("go with %q and %q: %v, want %s", tc.note, tc.files, err, tc.want)
		}
	}
	if err := goes("Raise the bound.", "open/a.yaml"); err != nil {
		t.Fatal(err)
	}
	if got := w.caseByID(c.ID); got.Status != cases.CaseResolved {
		t.Fatalf("the case is %s, want it resolved by the go", got.Status)
	}
}
