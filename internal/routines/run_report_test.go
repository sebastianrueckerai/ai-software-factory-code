package routines_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A report routine files no card and ends reported; under tell inbox the
// inbox hears the title and the brief, under tell quiet nobody hears.
func TestAReportRoutineReports(t *testing.T) {
	for _, tell := range []string{policy.TellInbox, policy.TellQuiet} {
		t.Run(tell, func(t *testing.T) {
			tr := bumpAsHuman(t)
			tr.Briefs = map[string]string{"routines/drift.md": "The reverts and the drift of the week.\n"}
			drift := policy.Routine{Name: "drift", Title: "Revert and drift report", Files: policy.FilesReport,
				Brief: "routines/drift.md", Schedule: []policy.Trigger{{Cron: "0 7 * * 1"}}, Tell: tell}
			w := newWorld(t, withRoutines(tr, codeProject, drift, mustRoutine(t, tr, codeProject, "audit")), nil)
			res, err := w.run(codeProject, "drift", "cron", at)
			if err != nil {
				t.Fatal(err)
			}
			if res.Outcome != "reported" || res.TaskID != "" {
				t.Fatalf("the run %+v, want it reported with no card", res)
			}
			if cards := w.taskRows(); len(cards) != 0 || len(w.wf.started) != 0 {
				t.Fatalf("cards %+v started %v, want none", cards, w.wf.started)
			}
			if runs := w.runs(codeProject, "drift"); len(runs) != 1 || runs[0].Outcome != "reported" || runs[0].Ended.IsZero() {
				t.Fatalf("the run rows %+v, want run 1 reported and ended", runs)
			}
			ev := w.events()
			if tell == policy.TellInbox {
				if len(ev) != 1 || ev[0].detail["poke"] == nil || !strings.Contains(ev[0].detail["poke"].(string), "Revert and drift report") {
					t.Fatalf("the events %+v, want the inbox told the title", ev)
				}
			} else if len(ev) != 1 || ev[0].detail["poke"] != nil {
				t.Fatalf("under tell quiet the events are %+v, want no poke", ev)
			}
		})
	}
}

// The long waits list names the cards whose case has been at a human for
// more than a day, the oldest wait first, once a day; a case resolved or
// still at a rung is not listed.
func TestTheLongWaitsListNamesTheCardsPastADay(t *testing.T) {
	tr := bumpAsHuman(t)
	tr.Document.TimeZone = "UTC"
	tr.Briefs = map[string]string{}
	waits := policy.Routine{Name: "long-waits", Title: "Cards waiting on a human", Files: policy.FilesReport,
		Pass: policy.PassLongWaits, Schedule: []policy.Trigger{{Cron: "0 8 * * *"}}, Tell: policy.TellInbox}
	w := newWorld(t, withRoutines(tr, codeProject, waits, mustRoutine(t, tr, codeProject, "audit")), nil)
	ctx := t.Context()
	now := time.Now()
	hand := func(id string, issue int64, title, problem, status string, since time.Duration) {
		t.Helper()
		if err := w.pg.CreateTask(ctx, kernel.Task{ID: id, Kind: "human", Status: "waiting-human", Repository: "sf/" + codeProject,
			IssueNumber: issue, Objective: title, Source: factoryd.SourceRoutine}); err != nil {
			t.Fatal(err)
		}
		w.exec(`INSERT INTO cases (task_id, repository, kind, state_key, status, problem, opened_at, resolved_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, id, "sf/"+codeProject, factoryd.CaseHumanCard, id, status, problem,
			now.Add(-since), func() any {
				if status == factoryd.CaseResolved {
					return now.Add(-since)
				}
				return nil
			}())
		var caseID int64
		if err := w.pg.DB().QueryRowContext(ctx, `SELECT id FROM cases WHERE task_id = $1`, id).Scan(&caseID); err != nil {
			t.Fatal(err)
		}
		w.exec(`INSERT INTO case_steps (case_id, rung, actor, started_at, read, did, outcome) VALUES ($1, 3, $2, $3, '[]', '[]', 'in_progress')`,
			caseID, factoryd.FactoryDecider, now.Add(-since))
	}
	// an empty day reports nothing
	if res, err := w.run(codeProject, "long-waits", "cron", at); err != nil || res.Outcome != "no change" {
		t.Fatalf("an empty day: %+v %v, want no change", res, err)
	}
	hand("t23", 23, "Twenty-three hours", "Approve the plan.", factoryd.CaseAtHuman, 23*time.Hour)
	hand("t25", 25, "Twenty-five hours", "Answer the plan question.", factoryd.CaseAtHuman, 25*time.Hour)
	hand("t30", 30, "Thirty hours", "Pick a\n  side.", factoryd.CaseAtHuman, 30*time.Hour)
	hand("tdone", 40, "Left the human", "Old ask.", factoryd.CaseResolved, 50*time.Hour)
	hand("topen", 41, "Still with a rung", "Rung ask.", factoryd.CaseOpen, 50*time.Hour)
	res, err := w.run(codeProject, "long-waits", "run-now", at.Add(time.Minute))
	if err != nil || res.Outcome != "reported" {
		t.Fatalf("the run: %+v %v, want it reported", res, err)
	}
	ev := w.events()
	if len(ev) != 2 || ev[1].detail["poke"] == nil {
		t.Fatalf("the run's events %+v, want the empty day's and the list's poke", ev)
	}
	poke := ev[1].detail["poke"].(string)
	list := poke[strings.Index(poke, "- #"):]
	if strings.Index(list, "#30") > strings.Index(list, "#25") || !strings.Contains(list, "#30") || !strings.Contains(list, "#25") {
		t.Errorf("the list does not name #30 before #25:\n%s", list)
	}
	if strings.Contains(list, "#23") || strings.Contains(list, "#40") || strings.Contains(list, "#41") {
		t.Errorf("the list names a card that waited under a day or left the human:\n%s", list)
	}
	if !strings.Contains(list, "Pick a side.") {
		t.Errorf("the problem's newlines are not joined:\n%s", list)
	}
	// a second run the same day reports nothing again
	if res, err := w.run(codeProject, "long-waits", "run-now", at.Add(2*time.Minute)); err != nil || res.Outcome != "no change" {
		t.Fatalf("the second run: %+v %v, want no change", res, err)
	}
}
