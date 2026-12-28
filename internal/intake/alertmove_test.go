package intake_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/signoztest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
)

// partMove is card #40 of a part's move on 2026-12-27, each time a clock time of
// that day, "" for none: its pause with an end before the card's, its merge, its end, and the question to a
// human after a return that failed, with its answer.
// It moves the nodes, stored data or neither.
type partMove struct {
	paused, lifted, merged, ended, asked, answered string
	nodes, data                                    bool
}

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
	if _, err := r.pg.Record(r.t.Context(), kernel.Event{Repository: alertsInfraRepo, TaskID: id, Kind: kernel.EventBumpFiled, Actor: "factory", Via: kernel.ViaFactoryd,
		Detail: map[string]any{"filed": upkeep.BumpFiled{Nodes: m.nodes, Data: m.data}}}); err != nil {
		r.t.Fatal(err)
	}
	if m.paused != "" {
		if _, err := r.pg.StartPause(r.t.Context(), id, "forgejo", alertsAt(moveAt(m.paused))); err != nil {
			r.t.Fatal(err)
		}
	}
	if m.lifted != "" {
		exec(`UPDATE factory_pause SET ended = $1`, moveAt(m.lifted))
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
		"a pause that ended before the question": {move: partMove{paused: "12:00:00", lifted: "12:30:00", merged: "12:10:00", asked: "12:30:00"},
			held: []string{"12:39:59"}, files: []string{"12:40:00"}},
		"a roll of the factory": {move: partMove{merged: "12:00:00"}, source: kernel.SourceRoll, files: []string{"12:05:00"}},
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
// does outside a move.
func TestTheHeldFiringsOfOneRuleFileOneCard(t *testing.T) {
	r := newAlertRig(t)
	alertsHumanDemo(r)
	partMove{merged: "12:10:00", ended: "13:00:00"}.seed(r, kernel.SourcePart)
	var listed []signoztest.Alert
	for i, pod := range []string{"a", "b"} {
		a, held := alertsFiring(fmt.Sprintf("fp-%d", i), "container restarts", "demo-staging", "demo-app", moveAt(fmt.Sprintf("12:2%d:00", i)), "pod", pod)
		alertsDeliver(r, a)
		listed = append(listed, held)
	}
	r.signoz.SetAlerts(listed...)
	alertsSweep(r, moveAt("13:10:00"))
	alertsSweep(r, moveAt("13:11:00"))
	cards, rows := movesAlerts(r), alertsRows(r)
	if len(cards) != 1 || len(rows) != 2 || rows[0].TaskID != cards[0].ID || rows[1].TaskID != cards[0].ID {
		t.Fatalf("%d cards for the rows %+v, want one card for both", len(cards), rows)
	}
}

// cronJob puts CronJob name of namespace ns, which runs every 2 minutes, with its
// runs: each started at a clock time, and completed 5 seconds later when ok.
func (r *alertRig) cronJob(ns, name string, runs map[string]bool) {
	const uid = "2b0c1f5e-3c55-4d0a-9d4e-7a1f0c9b8e21"
	r.api.Put("/apis/batch/v1/namespaces/"+ns+"/cronjobs/"+name, fmt.Sprintf(`{"metadata":{"uid":%q},"spec":{"schedule":"*/2 * * * *"}}`, uid))
	for clock, ok := range runs {
		status := fmt.Sprintf(`{"startTime":%q}`, moveAt(clock))
		if ok {
			status = fmt.Sprintf(`{"startTime":%q,"completionTime":%q}`, moveAt(clock), alertsAt(moveAt(clock)).Add(5*time.Second).Format(time.RFC3339))
		}
		r.api.Put("/apis/batch/v1/namespaces/"+ns+"/jobs/"+name+"-"+strings.ReplaceAll(clock, ":", ""),
			fmt.Sprintf(`{"metadata":{"ownerReferences":[{"kind":"CronJob","name":%q,"uid":%q}]},"status":%s}`, name, uid, status))
	}
}

// machineryRig is a rig whose project demo-app has the namespaces of the
// machinery that moves the parts.
func machineryRig(t *testing.T) *alertRig {
	r := newAlertRig(t)
	demo := seedProject(demoRepo)
	demo.Namespaces = []string{"demo-staging", "part-guard", "node-update"}
	r.setPolicy(treeOf(directTracks, map[string]policy.ProjectConfig{"demo-app": demo}))
	namespace(r.api, "part-guard", "demo-app")
	namespace(r.api, "node-update", "demo-app")
	alertsHumanDemo(r)
	return r
}

func jobFailed(r *alertRig, ns, job, clock string) {
	a, _ := alertsFiring("fp-"+job, "Job failed", ns, "demo-app", moveAt(clock), "event", "true", "k8s.object.name", job)
	alertsDeliver(r, a)
}

// An event tells what happened, so a move holds none: it files as it does
// outside a move. Only a failed Job of the machinery that this move uses is the
// business of the move's card, wherever it runs, and files nothing: node-update for
// the nodes, part-guard for stored data. A stop of the other one is news.
func TestAnEventInAMoveFilesUnlessItIsTheMovesOwnJob(t *testing.T) {
	data, nodes := partMove{data: true}, partMove{nodes: true}
	for name, tc := range map[string]struct {
		rule, ns, object string
		at               string
		move             partMove
		files            bool
	}{
		"premium served by another model":        {"Premium served by another model", "demo-staging", "", "12:21:00", data, true},
		"another Job":                            {"Job failed", "demo-staging", "dump", "12:21:00", data, true},
		"a run of part-guard":                    {"Job failed", "part-guard", "part-guard-29965810", "12:21:00", data, false},
		"a run of node-update":                   {"Job failed", "node-update", "node-update-29965810", "12:21:00", nodes, false},
		"a run of kubernetes-update":             {"Job failed", "node-update", "kubernetes-update-29965810", "12:21:00", nodes, false},
		"node-update stops while data moves":     {"Job failed", "node-update", "node-update-29965810", "12:21:00", data, true},
		"part-guard stops while the nodes move":  {"Job failed", "part-guard", "part-guard-29965810", "12:21:00", nodes, true},
		"its Job elsewhere while the nodes move": {"Job failed", "demo-staging", "part-guard-dump-1", "12:21:00", nodes, true},
		"a Job of part-guard, no data moves":     {"Job failed", "part-guard", "part-guard-29965810", "12:21:00", partMove{}, true},
		"a Job that part-guard starts":           {"Job failed", "demo-staging", "part-guard-dump-1", "12:21:00", data, false},
		"such a Job after the window":            {"Job failed", "demo-staging", "part-guard-dump-1", "13:10:00", data, true},
		"a HelmRelease named as the machinery":   {"HelmRelease failed or went back", "demo-staging", "part-guard-x", "12:21:00", data, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := machineryRig(t)
			tc.move.paused, tc.move.merged, tc.move.ended = "12:00:00", "12:10:00", "13:00:00"
			tc.move.seed(r, kernel.SourcePart)
			a, listed := alertsFiring("fp", tc.rule, tc.ns, "demo-app", moveAt(tc.at), "event", "true", "k8s.object.name", tc.object)
			alertsDeliver(r, a)
			alertsDeliver(r, a) // SigNoz tells it again
			r.signoz.SetAlerts(listed)
			alertsSweep(r, moveAt("13:20:00"))
			rows := alertsRows(r)
			if n := len(movesAlerts(r)); len(rows) != 1 || (n == 1) != tc.files || (rows[0].Verdict == alerts.VerdictNoise) == tc.files {
				t.Fatalf("%d cards, rows %+v; want files %v", n, rows, tc.files)
			}
			const names = "The alert fired during the move of card #40, which changed a part of the cluster, or less than 10 minutes after it. That card says whether the factory took the move back."
			if tc.files && strings.Contains(movesAlerts(r)[0].Objective, names) != (tc.at < "13:10:00") {
				t.Errorf("the card says %q, want the move's name in its window alone", movesAlerts(r)[0].Objective)
			}
		})
	}
}

// A stop of part-guard or node-update fails one run, and every run after it
// succeeds and does nothing. While the job's state keeps the stop its failure
// stands: the card opens at once, and no later run closes it. Once the state
// keeps none, a later run that completed closes it, and opens no card.
func TestAStopOfAPartsMachineryStandsAsLongAsItsState(t *testing.T) {
	for _, ns := range []string{"part-guard", "node-update"} {
		r := machineryRig(t)
		stop := func(key string) {
			r.api.Put("/api/v1/namespaces/"+ns+"/configmaps/state", fmt.Sprintf(`{"data":{"stopped":%q}}`, key))
		}
		r.cronJob(ns, ns, map[string]bool{"12:20:00": false, "12:22:00": true})
		stop("flux:1")
		jobFailed(r, ns, ns+"-122000", "12:20:30")
		cards := movesAlerts(r)
		if len(cards) != 1 || cards[0].Kind != "human" {
			t.Fatalf("%s stopped: cards %+v, want one of a human", ns, cards)
		}
		closed := func() bool {
			if err := r.alerts.CloseGoneEvents(t.Context()); err != nil {
				t.Fatal(err)
			}
			return kernel.Final(movesAlerts(r)[0].Status)
		}
		if closed() {
			t.Fatalf("%s: the card closed while the stop stands", ns)
		}
		stop("")
		if !closed() {
			t.Fatalf("%s: the card stays open after the stop went and a run completed", ns)
		}
		r.cronJob(ns, ns, map[string]bool{"12:30:00": false, "12:32:00": true})
		jobFailed(r, ns, ns+"-123000", "12:30:30")
		if n := len(movesAlerts(r)); n != 1 {
			t.Fatalf("%s: a failure with no stop and a later good run made %d cards, want the first alone", ns, n)
		}
	}
}
