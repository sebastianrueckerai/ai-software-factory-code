package intake_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/signoztest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// partMove is card #40 of a part's move on 2026-12-27, each time a clock time of
// that day, "" for none: its pause, its merge, its end, and the question to a
// human after a return that failed, with its answer.
type partMove struct{ paused, merged, ended, asked, answered string }

func moveAt(clock string) string { return "2026-12-27T" + clock + "Z" }

func (m partMove) seed(r *alertRig, source string) {
	r.t.Helper()
	exec := func(q string, args ...any) {
		if _, err := r.pg.DB().ExecContext(r.t.Context(), q, args...); err != nil {
			r.t.Fatal(err)
		}
	}
	const id = "t-move"
	if err := r.pg.InsertTask(r.t.Context(), kernel.Task{ID: id, Kind: "agent", Track: "direct", Status: "in-review", Source: source, Repository: alertsInfraRepo, IssueNumber: 40}, ""); err != nil {
		r.t.Fatal(err)
	}
	if m.paused != "" {
		if _, err := r.pg.StartPause(r.t.Context(), id, "forgejo", alertsAt(moveAt(m.paused))); err != nil {
			r.t.Fatal(err)
		}
	}
	if m.merged != "" {
		if _, err := r.pg.Record(r.t.Context(), kernel.Event{Repository: alertsInfraRepo, TaskID: id, Kind: kernel.EventPartStep, Actor: "factory", Via: kernel.ViaFactoryd,
			Detail: map[string]any{"step": kernel.PartMerged + "abc1234.", "merged_at": moveAt(m.merged)}}); err != nil {
			r.t.Fatal(err)
		}
	}
	if m.asked != "" {
		status, answered := "at_human", any(nil)
		if m.answered != "" {
			status, answered = "resolved", moveAt(m.answered)
		}
		exec(`INSERT INTO cases (task_id, kind, state_key, status, problem, opened_at, resolved_at) VALUES ($1, 'roll_revert', 'k', $2, 'p', $3, $4)`, id, status, moveAt(m.asked), answered)
	}
	if m.ended != "" {
		exec(`UPDATE tasks SET status = 'done', finished_at = $2 WHERE id = $1`, id, moveAt(m.ended))
	}
}

// movesAlerts are the cards that an alert filed.
func movesAlerts(r *alertRig) []kernel.Task {
	return slices.DeleteFunc(alertsTasks(r), func(k kernel.Task) bool { return k.Source != kernel.SourceAlert })
}

// The window of a move opens with its pause, or with its merge when it pauses
// nothing, and closes 10 minutes after the card ended. The wait for a human's
// answer lies outside it once the pause is over.
func TestAnAlertInTheWindowOfAMoveIsHeld(t *testing.T) {
	for name, tc := range map[string]struct {
		move   partMove
		source string
		held   []string
		files  []string
	}{
		"a move with a pause": {move: partMove{paused: "12:00:00", merged: "12:30:00", ended: "13:00:00"},
			held: []string{"12:00:00", "12:29:00", "13:09:59"}, files: []string{"11:59:59", "13:10:00"}},
		"a move with no pause": {move: partMove{merged: "12:30:00", ended: "13:00:00"},
			held: []string{"12:30:00", "13:09:59"}, files: []string{"12:29:59", "13:10:00"}},
		"a move that runs for hours": {move: partMove{merged: "06:00:00"}, held: []string{"15:00:00"}},
		"a card before its merge":    {files: []string{"12:00:00"}},
		"a human is asked": {move: partMove{merged: "12:00:00", asked: "12:30:00", answered: "14:00:00"},
			held: []string{"12:39:59", "14:00:00"}, files: []string{"12:40:00", "13:59:59"}},
		"a human is asked under the pause": {move: partMove{paused: "12:00:00", merged: "12:10:00", asked: "12:30:00"}, held: []string{"15:00:00"}},
		"a roll of the factory":            {move: partMove{merged: "12:00:00"}, source: kernel.SourceRoll, files: []string{"12:05:00"}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAlertRig(t)
			source := tc.source
			if source == "" {
				source = kernel.SourcePart
			}
			tc.move.seed(r, source)
			for i, at := range slices.Concat(tc.held, tc.files) {
				a, _ := alertsFiring(fmt.Sprintf("fp-%d", i), fmt.Sprintf("rule %d", i), "demo-staging", "demo-app", moveAt(at))
				alertsDeliver(r, a)
			}
			for i, row := range alertsRows(r) {
				if want := i < len(tc.held); alertsHeld(row) != want {
					t.Errorf("the alert at %v is held: %v, want %v", row.Detail["starts_at"], alertsHeld(row), want)
				}
			}
			if got := len(movesAlerts(r)); got != len(tc.files) {
				t.Errorf("%d cards, want %d", got, len(tc.files))
			}
		})
	}
}

// Forgejo is away for 3 minutes under a pause and the chain poller stops: no
// human hears of it. An alert that still fires when the window closes, 10
// minutes after the move's end, files its card then, and once.
func TestAnAlertOfAMoveIsJudgedOnceTheMoveEnded(t *testing.T) {
	r := newAlertRig(t)
	alertsHumanDemo(r)
	partMove{paused: "12:00:00", merged: "12:10:00", ended: "13:00:00"}.seed(r, kernel.SourcePart)
	alertsDeliver(r, alertsPoller("firing", "fp-poller", codeRepo, moveAt("12:11:00"), alertsNeverEnds))
	stays, listed := alertsFiring("fp-stays", "container restarts", "demo-staging", "demo-app", moveAt("12:12:00"))
	alertsDeliver(r, stays)
	r.signoz.SetAlerts(listed)
	alertsSweep(r, moveAt("12:15:00")) // SigNoz no longer lists the poller's
	rows := alertsRows(r)
	if len(rows) != 2 || rows[0].Verdict != alerts.VerdictNoise || !alertsHeld(rows[1]) || rows[1].Detail["roll_window"] != "the move of card #40" || len(movesAlerts(r)) != 0 {
		t.Fatalf("in the move: rows %+v, %d cards; want one noise, one held, no card", rows, len(movesAlerts(r)))
	}
	alertsSweep(r, moveAt("13:09:59"))
	if n := len(movesAlerts(r)); n != 0 {
		t.Fatalf("a second before the window closes: %d cards, want none", n)
	}
	alertsSweep(r, moveAt("13:10:00"))
	alertsSweep(r, moveAt("13:11:00"))
	cards := movesAlerts(r)
	if len(cards) != 1 || cards[0].Kind != "human" || cards[0].ID != rows[1].TaskID ||
		!strings.Contains(cards[0].Objective, "The alert fired during the move of card #40, which changed a part of the cluster. The move ended more than 10 minutes ago, and the cause still stands.") {
		t.Fatalf("the window closed: cards %+v, want the one of the alert that still fires", cards)
	}
}

// A rule that fires on two series in a move files one card at its end, as it
// does outside a move, and so do two failed runs of one CronJob.
func TestTheHeldFiringsOfOneRuleFileOneCard(t *testing.T) {
	r := newAlertRig(t)
	alertsHumanDemo(r)
	partMove{merged: "12:10:00", ended: "13:00:00"}.seed(r, kernel.SourcePart)
	var listed []signoztest.Alert
	for i, l := range [][]string{{"pod", "a"}, {"pod", "b"}, {"event", "true", "k8s.object.name", "dump-100"}, {"event", "true", "k8s.object.name", "dump-101"}} {
		rule := "container restarts"
		if i > 1 {
			rule = "Job failed"
		}
		a, held := alertsFiring(fmt.Sprintf("fp-%d", i), rule, "demo-staging", "demo-app", moveAt(fmt.Sprintf("12:2%d:00", i)), l...)
		alertsDeliver(r, a)
		listed = append(listed, held)
	}
	r.signoz.SetAlerts(listed...)
	alertsSweep(r, moveAt("13:10:00"))
	alertsSweep(r, moveAt("13:11:00"))
	cards, rows := movesAlerts(r), alertsRows(r)
	if len(cards) != 2 || len(rows) != 4 {
		t.Fatalf("%d cards and %d rows, want a card for each rule and the 4 rows", len(cards), len(rows))
	}
	if rows[0].TaskID != rows[1].TaskID || rows[2].TaskID != rows[3].TaskID || rows[0].TaskID == rows[2].TaskID {
		t.Fatalf("the rows are on the cards %s, %s, %s and %s; want one card for each rule", rows[0].TaskID, rows[1].TaskID, rows[2].TaskID, rows[3].TaskID)
	}
}

// An event ends by itself 15 minutes after what it tells, so its later fact
// judges it at the end of the move, not its resolve: a Job whose CronJob
// completed a later run and a HelmRelease that is Ready are noise, a Job with no
// later run files its card. The job of the move itself fails and goes on: no
// second card beside the move's.
func TestAnEventInAMoveIsJudgedByItsLaterFact(t *testing.T) {
	r := newAlertRig(t)
	alertsHumanDemo(r)
	partMove{paused: "12:00:00", merged: "12:10:00", ended: "13:00:00"}.seed(r, kernel.SourcePart)
	job := func(cron, run, started, completed string) {
		path := "/apis/batch/v1/namespaces/demo-staging/cronjobs/" + cron
		if _, ok := r.api.Object(path); !ok {
			r.api.Put(path, `{"spec":{"schedule":"*/2 * * * *"}}`)
		}
		obj, _ := r.api.Object(path)
		status := fmt.Sprintf(`{"startTime":%q}`, moveAt(started))
		if completed != "" {
			status = fmt.Sprintf(`{"startTime":%q,"completionTime":%q}`, moveAt(started), moveAt(completed))
		}
		r.api.Put("/apis/batch/v1/namespaces/demo-staging/jobs/"+cron+"-"+run, fmt.Sprintf(`{"metadata":{"ownerReferences":[{"kind":"CronJob","name":%q,"uid":%q}]},"status":%s}`,
			cron, obj["metadata"].(map[string]any)["uid"], status))
	}
	job("part-guard", "100", "12:20:00", "")
	job("part-guard", "102", "12:22:00", "12:23:00")
	job("dump", "100", "12:20:00", "")
	var listed []signoztest.Alert
	for fp, of := range map[string][2]string{"fp-guard": {"Job failed", "part-guard-100"}, "fp-dump": {"Job failed", "dump-100"}, "fp-helm": {"HelmRelease failed or went back", "gone"}} {
		a, l := alertsFiring(fp, of[0], "demo-staging", "demo-app", moveAt("12:21:00"), "event", "true", "k8s.object.name", of[1])
		alertsDeliver(r, a)
		listed = append(listed, l)
	}
	r.signoz.SetAlerts(listed...)
	alertsSweep(r, moveAt("12:30:00"))
	r.signoz.SetAlerts() // the 15 minutes are over
	alertsSweep(r, moveAt("12:37:00"))
	alertsSweep(r, moveAt("13:09:59"))
	for _, row := range alertsRows(r) {
		if !alertsHeld(row) || row.Detail["resolved_at"] != moveAt("12:37:00") {
			t.Fatalf("in the window: %+v, want it held, resolved at 12:37", row)
		}
	}
	if n := len(movesAlerts(r)); n != 0 {
		t.Fatalf("in the window: %d cards, want none", n)
	}
	alertsSweep(r, moveAt("13:10:00"))
	alertsSweep(r, moveAt("13:11:00"))
	cards := movesAlerts(r)
	if len(cards) != 1 {
		t.Fatalf("%d cards, want the dump's alone", len(cards))
	}
	for _, row := range alertsRows(r) {
		if dump := row.Fingerprint == "fp-dump"; dump != (row.TaskID == cards[0].ID) || dump == (row.Verdict == alerts.VerdictNoise) {
			t.Errorf("%s: verdict %q, task %s; want the dump's card and noise for the others", row.Fingerprint, row.Verdict, row.TaskID)
		}
	}
}
