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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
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
		Read: []cases.CaseRead{{Tool: policy.ToolInspect, Args: `{"command":"kubectl describe node"}`, Bytes: 900}}, Work: func(context.Context) (int64, error) { return 0, nil }}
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
		"The factory closes the card by itself when the alert clears. That has not happened yet.\n\nChoices:\n- `go`: a change in demo-app/demo-app\n\nFind the cause of the alert. Then end case %[1]d with one call.\n1. Call `inspect` on what the alert names: the object, its events and its log.\n", c.ID)
	if err != nil || !strings.Contains(statement, want) || !strings.Contains(statement, fmt.Sprintf("Each call takes `task_id` %s and `case_id` %d.", card.ID, c.ID)) || !factoryd.StatementEnds(card, c.Kind) {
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
	// each return asks on the issue by one comment; the issue itself asked first
	returns := func(want int) {
		t.Helper()
		is := w.fj.Issue(demoRepo, w.taskNow(card.ID).IssueNumber)
		w.fj.Edit(func() {
			if len(is.Comments) != want || want > 0 && !strings.Contains(is.Comments[want-1].Body, "the alert still fires") {
				t.Errorf("the issue has the comments %+v, want %d that say the alert still fires", is.Comments, want)
			}
		})
	}
	returns(0)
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
	returns(1)
	if res, err := human(cases.AnswerDone, "I did it"); err != nil || !res.Slept {
		t.Fatalf("I did it again: %+v, %v; want it asleep", res, err)
	}
	c = dueNow(w, m, c.ID)
	if happened, _ := c.Facts["happened"].(string); c.Status != cases.CaseAtHuman || strings.Count(happened, "A human said that the work is done") != 1 {
		t.Errorf("after a second time the case is %s with the story %q, want it at the human and the sentence once", c.Status, happened)
	}
	returns(2)
}

// A monitor flag that asks nothing takes no "It is fine, go on": its card's
// session goes on without it, and the flag ends by its own fact.
func TestAFlagThatAsksNothingTakesNoSettle(t *testing.T) {
	w := newWorld(t)
	ctx := t.Context()
	w.task("t-run", "running", func(k *kernel.Task) { k.IssueNumber = 906 })
	c, _, err := w.pg.OpenCase(ctx, cases.Case{TaskID: "t-run", Repository: demoRepo, Kind: casekinds.CaseMonitorFlag, StateKey: "session_no_push|session 1",
		Problem: "Monitor flag: session_no_push", Facts: map[string]any{"flag": "session_no_push", "detail": "session 1"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.pg.AppendCaseStep(ctx, cases.CaseStep{CaseID: c.ID, Rung: 2, Actor: kernel.ChatUser, Outcome: cases.StepHandedUp}); err != nil {
		t.Fatal(err)
	}
	if err := w.pg.ToHuman(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	_, err = w.r.Act(ctx, factoryd.ActInput{TaskID: "t-run", CaseID: c.ID, By: "alice", Via: kernel.ViaButton, Rung: 3, Res: cases.Resolution{Action: cases.ActSettle, Note: "Noted"}})
	const want = "This notice asks nothing. The factory ends it once what it says is over, or once its card merges or ends. Until then, take “Not now”."
	if err == nil || err.Error() != want {
		t.Errorf("the settle: %v\nwant %s", err, want)
	}
	if got := w.caseByID(c.ID); got.Status != cases.CaseAtHuman {
		t.Errorf("the case is %s, want it still at the human", got.Status)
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
	fix := w.fj.AddIssue(demoRepo, w.fj.BotUser, "Repair the disk", "x")
	w.task("t-fix", "running", func(k *kernel.Task) {
		k.Source, k.IssueNumber, k.Objective = kernel.SourceAlert, fix.Number, "Repair the disk"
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
	if err != nil || !ok || row.TaskID != "t-fix" || row.Verdict != alerts.VerdictSameCause || row.Detail["same_as"] != "t-fix" || row.Detail["issue"] != float64(fix.Number) {
		t.Fatalf("the alert %+v, %v; want it on t-fix as the same cause", row, err)
	}
	if c := w.caseByID(c.ID); c.Status != cases.CaseResolved {
		t.Fatalf("the case is %s, want it resolved by the join", c.Status)
	}
	w.fj.Edit(func() {
		said := fix.Comments
		if len(said) != 1 || !strings.HasPrefix(said[0].Body, "The alert of card \u201cSigNoz fires the alert on demo\u201d joined this card as the same cause:") || !strings.Contains(said[0].Body, "The same disk.") {
			t.Errorf("the comments on the joined card %+v, want one that names the alert's card and the fact", said)
		}
	})
}

// What code can check of the project agent's answer stands before it takes it: a
// look at the cluster in the turn, the words that name the cause, and for a go
// the files as clean paths that the policy leaves open to agents.
func TestTheAgentsAnswerNeedsItsGrounds(t *testing.T) {
	w := newWorld(t)
	w.task("t-fix", "running", func(k *kernel.Task) {
		k.Source, k.IssueNumber, k.Objective = kernel.SourceAlert, 901, "Repair the disk"
	})
	card, c := alertCase(w, w.monitor(), nodeGone)
	answers := func(choice, note string, read bool, files ...string) error {
		in := agentAnswers(card, c, choice, note)
		if !read {
			in.Read = []cases.CaseRead{{Tool: "card", Bytes: 900}}
		}
		if files != nil {
			in.Res.Args = map[string]any{"files": files}
		}
		_, err := w.r.Act(t.Context(), in)
		return err
	}
	const noRead = "You read nothing of the cluster in this turn. Call `inspect` on what the alert names, then call `answer` again."
	const noFact = "`text` is empty. Name the fact that shows the cause, then call `answer` again."
	noPath := func(path string) string {
		return fmt.Sprintf("%q in `files` is no path. Write each file as its path from the root of the repository, such as deploy/app.yaml, then call `answer` again.", path)
	}
	for _, tc := range []struct {
		choice, note string
		read         bool
		files        []string
		want         string
	}{
		{cases.AnswerWait, "The node boots.", false, nil, noRead},
		{"same:t-fix", "The same disk.", false, nil, noRead},
		{cases.AnswerGo, "Raise the bound.", false, []string{"open/a.yaml"}, noRead},
		{cases.AnswerWait, "", true, nil, noFact},
		{"same:t-fix", "Same cause as card #901", true, nil, noFact},
		{cases.AnswerGo, "", true, []string{"open/a.yaml"}, "`text` is empty. Write the cause and the change, then call `answer` again."},
		{cases.AnswerGo, "Raise the bound.", true, nil, "`files` is empty. List the files to change, then call `answer` again."},
		{cases.AnswerGo, "Raise the bound.", true, []string{"open/a.yaml", "`.forgejo/workflows/ci.yml`"}, noPath("`.forgejo/workflows/ci.yml`")},
		{cases.AnswerGo, "Raise the bound.", true, []string{"- open/a.yaml"}, noPath("- open/a.yaml")},
		{cases.AnswerGo, "Raise the bound.", true, []string{"/open/a.yaml"}, noPath("/open/a.yaml")},
		{cases.AnswerGo, "Raise the bound.", true, []string{"open/../.forgejo/workflows/ci.yml"}, noPath("open/../.forgejo/workflows/ci.yml")},
		{cases.AnswerGo, "Raise the bound.", true, []string{"open/a.yaml", ".forgejo/workflows/ci.yml"}, "File .forgejo/workflows/ci.yml is closed to agents. Call `hand_up` with the cause and the change."},
	} {
		if err := answers(tc.choice, tc.note, tc.read, tc.files...); err == nil || err.Error() != tc.want {
			t.Errorf("%s with %q, a read %v and %q: %v, want %s", tc.choice, tc.note, tc.read, tc.files, err, tc.want)
		}
	}
	if err := answers(cases.AnswerGo, "Raise the bound.", true, "open/a.yaml"); err != nil {
		t.Fatal(err)
	}
	if got := w.caseByID(c.ID); got.Status != cases.CaseResolved {
		t.Fatalf("the case is %s, want it resolved by the go", got.Status)
	}
}

// Only a human ends the card of an event, of the platform's deaths and of an
// analysis, and with a reason that the case keeps: the project agent's close is
// refused also while the card stands at the human.
func TestOnlyAHumanEndsACardThatNothingClears(t *testing.T) {
	for name, tc := range map[string]struct {
		source string
		facts  map[string]any
		event  bool
		offers []string
	}{
		"an event":            {kernel.SourceAlert, nil, true, []string{"go", "done", "park", "close"}},
		"an analysis":         {kernel.SourceAlert, map[string]any{factoryd.AnalysisFact: nodeGone}, false, []string{"go", "park", "close"}},
		"the platform deaths": {kernel.SourcePlatformDeaths, nil, false, []string{"go", "park", "close"}},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			ctx := t.Context()
			w.repo()
			card, err := factoryd.EscalateToHumanWith(ctx, w.pg, w.f, kernel.Repo{Owner: "demo-app", Name: "demo-app"},
				cases.HumanQuestion{Ask: "Look at it", Why: "It may point at a fault.", Info: "x", Choices: factoryd.HumanDoneChoices}, "factoryd", kernel.Task{Source: tc.source}, tc.facts)
			if err != nil {
				t.Fatal(err)
			}
			if tc.event {
				if _, err := w.pg.InsertAlert(ctx, alerts.Alert{Kind: alerts.AlertSigNoz, Source: "Job failed", TaskID: card.ID, Fingerprint: "fp", Detail: map[string]any{"starts_at": "2026-12-22T14:00:00Z", "event": true}}); err != nil {
					t.Fatal(err)
				}
			}
			c := w.openCases(card.ID)[0]
			w.exec(`UPDATE cases SET status = 'at_human', owner_rung = 3, next_wake_at = NULL WHERE id = $1`, c.ID)
			w.setStatus(card.ID, "waiting-human")
			card = w.taskNow(card.ID)
			if _, err := w.r.Act(ctx, agentAnswers(card, c, cases.ActClose, "Nothing to do.")); err == nil || !strings.HasPrefix(err.Error(), "Only a human can end card ") {
				t.Errorf("the project agent's close: %v, want it refused", err)
			}
			takes, humans, err := w.r.RungTwoChoices(ctx, c.ID)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, o := range append(takes, humans...) {
				got = append(got, o.Value)
			}
			if !slices.Equal(got, tc.offers) {
				t.Errorf("the choices %q, want %q", got, tc.offers)
			}
			human := func(choice, note string) error {
				_, err := w.r.Act(ctx, factoryd.ActInput{TaskID: card.ID, CaseID: c.ID, By: "alice", Via: kernel.ViaButton, Rung: 3, Res: cases.Resolution{Action: choice, Note: note},
					Work: func(context.Context) (int64, error) { return 0, nil }})
				return err
			}
			if err := human("noted", "Noted"); err == nil || !strings.Contains(err.Error(), "End the card (close)") {
				t.Errorf("a choice stored by the code before: %v, want it refused with the choices", err)
			}
			const noReason = "The end of this card needs your reason. Write it in the note, then press \u201cEnd the card\u201d again."
			if err := human(cases.ActClose, ""); err == nil || err.Error() != noReason {
				t.Errorf("the end without words: %v, want %s", err, noReason)
			}
			if err := human(cases.ActClose, "The node is sold."); err != nil {
				t.Fatal(err)
			}
			if got := w.caseByID(c.ID); got.Status != cases.CaseResolved || got.Resolution == nil || !strings.Contains(got.Resolution.Reason, "The node is sold.") {
				t.Errorf("the case %s with %+v, want it resolved with the reason", got.Status, got.Resolution)
			}
		})
	}
}

// A notice ends by the fact it tells. No answer ends it, neither "End the card"
// nor a choice that an older ask stored, and its choices are the real actions
// and "Not now".
func TestANoticeTakesNoAnswerThatOnlyEndsIt(t *testing.T) {
	for source, want := range map[string]string{
		kernel.SourceMonthCap:       "the month ends or the limit no longer stops model calls, so no answer ends it. Take one of its choices: Not now (park).",
		kernel.SourceFreezeCard:     "the provider's limit resets and the model class answers again, so no answer ends it. Take one of its choices: Retry now (retry), Not now (park).",
		kernel.SourceProviderOutage: "the model provider answers the project agent again, so no answer ends it. Take one of its choices: Not now (park).",
		kernel.SourceChatBudget:     "the chat's budget rises or the month ends, so no answer ends it. Take one of its choices: Add money to the chat (fund_chat), Not now (park).",
	} {
		t.Run(source, func(t *testing.T) {
			w := newWorld(t)
			w.task("t-notice", "waiting-human", func(k *kernel.Task) { k.Kind, k.Source, k.IssueNumber = "human", source, 905 })
			c := w.humanCase("t-notice", casekinds.CaseHumanCard, "A notice")
			for _, choice := range []string{"noted", cases.ActClose, cases.AnswerDone} {
				_, err := w.r.Act(t.Context(), factoryd.ActInput{TaskID: "t-notice", CaseID: c.ID, By: "alice", Via: kernel.ViaButton, Rung: 3,
					Res: cases.Resolution{Action: choice, Note: "Noted"}, Work: func(context.Context) (int64, error) { t.Error("the answer closed the card"); return 0, nil }})
				if err == nil || err.Error() != "The factory ends card #905 when "+want {
					t.Errorf("%s: %v\nwant The factory ends card #905 when %s", choice, err, want)
				}
			}
			if got := w.caseByID(c.ID); got.Status != cases.CaseAtHuman {
				t.Errorf("the case is %s, want it still at the human", got.Status)
			}
		})
	}
}
