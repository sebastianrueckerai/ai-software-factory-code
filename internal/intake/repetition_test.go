package intake_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/signoztest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// repeatsFirings are the firings recorded, by their start.
func repeatsFirings(r *alertRig) []alerts.Firing {
	r.t.Helper()
	got, err := r.pg.FiringsSince(context.Background(), time.Time{})
	if err != nil {
		r.t.Fatal(err)
	}
	return got
}

// repeatsPass runs RepetitionPass at at.
func repeatsPass(r *alertRig, at time.Time) {
	r.t.Helper()
	if err := r.alerts.RepetitionPass(context.Background(), at); err != nil {
		r.t.Fatal(err)
	}
}

// The alerts of December that the answer Noted closed, by how long each fired:
// no room 15 minutes, the chain poller 5 and Forgejo's errors 10 wait for their
// clear before a card. Of the 23 cards, the firings of 18.5, 22.8 and 258
// minutes alone file one, and each firing is recorded with both its times.
func TestAShortFiringFilesNoCardAndCounts(t *testing.T) {
	r := newAlertRig(t)
	ctx := context.Background()
	alertsHumanDemo(r)
	const poller, forgejo = "Chain poller stopped", "Forgejo 5xx rate above 5 %"
	rooms := []time.Duration{258 * time.Minute, 18*time.Minute + 29*time.Second, 150 * time.Second, 80 * time.Second, 210 * time.Second, 370 * time.Second,
		12 * time.Minute, 11*time.Minute + 40*time.Second, 330 * time.Second, 22*time.Minute + 50*time.Second, 440 * time.Second}
	start := time.Now().UTC().Truncate(time.Second)
	cards := func() (n int) {
		for _, k := range alertsTasks(r) {
			if k.Source == kernel.SourceAlert {
				n++
			}
		}
		return n
	}
	filed := 0
	for i, long := range rooms {
		hold := chain.RunnerHold{Key: "no-room", Words: alerts.NoRoomWords, At: start, Lines: []string{"job 7 gets no runner pod"}}
		for at := start; at.Before(start.Add(long)); at = at.Add(time.Minute) {
			if err := r.alerts.RunnerPass(ctx, []chain.RunnerHold{hold}, false, at); err != nil {
				t.Fatal(err)
			}
		}
		if err := r.alerts.RunnerPass(ctx, nil, true, start.Add(long)); err != nil {
			t.Fatal(err)
		}
		if long >= 15*time.Minute {
			filed++
		}
		if n := cards(); n != filed {
			t.Fatalf("no room %d, %s long: %d cards, want %d", i, long, n, filed)
		}
		start = start.Add(long + 2*time.Hour)
	}
	if filed != 3 {
		t.Fatalf("%d cards, want 3", filed)
	}
	for _, tc := range []struct {
		rule string
		long time.Duration
		card bool
	}{{poller, 4 * time.Minute, false}, {poller, 2 * time.Minute, false}, {poller, 3 * time.Minute, false}, {forgejo, 5 * time.Minute, false}, {forgejo, 6 * time.Minute, false},
		{poller, 6 * time.Minute, true}, {forgejo, 11 * time.Minute, true}} {
		at := start
		stamp := at.Format(time.RFC3339)
		a, listed := alertsFiring("fp-"+stamp, tc.rule, "demo-staging", "demo-app", stamp)
		alertsDeliver(r, a)
		for ; at.Before(start.Add(tc.long)); at = at.Add(time.Minute) {
			r.signoz.SetAlerts(listed)
			alertsSweep(r, at.Format(time.RFC3339))
		}
		if tc.card {
			filed++
		}
		if n := cards(); n != filed {
			t.Fatalf("%s for %s: %d cards, want %d", tc.rule, tc.long, n, filed)
		}
		r.signoz.SetAlerts([]signoztest.Alert{}...)
		alertsSweep(r, start.Add(tc.long).Format(time.RFC3339))
		start = start.Add(tc.long + 2*time.Hour)
	}
	fired := repeatsFirings(r)
	if len(fired) != len(rooms)+7 {
		t.Fatalf("%d firings recorded, want %d", len(fired), len(rooms)+7)
	}
	for i, f := range fired {
		if f.EndedAt == nil {
			t.Errorf("firing %d of %s has no end", i, f.Rule)
		} else if i < len(rooms) && f.EndedAt.Sub(f.StartedAt) != rooms[i] {
			t.Errorf("firing %d lasted %s, want %s", i, f.EndedAt.Sub(f.StartedAt), rooms[i])
		}
	}
}

// december are December's firings of the three noisy rules as the factory
// stored them, the poller's series of one burst once.
var december = []struct{ rule, from, to string }{
	{"poller", "2026-12-08T23:03:21Z", "2026-12-08T23:06:21Z"},
	{"room", "2026-12-09T04:42:58Z", "2026-12-09T04:44:38Z"},
	{"poller", "2026-12-09T10:23:21Z", "2026-12-09T10:25:21Z"},
	{"room", "2026-12-10T20:19:29Z", "2026-12-10T20:26:00Z"},
	{"room", "2026-12-11T00:05:39Z", "2026-12-11T00:06:09Z"},
	{"poller", "2026-12-16T16:35:46Z", "2026-12-16T16:37:46Z"},
	{"room", "2026-12-17T22:52:08Z", "2026-12-17T22:57:37Z"},
	{"room", "2026-12-18T00:10:38Z", "2026-12-18T00:23:47Z"},
	{"room", "2026-12-19T12:29:12Z", "2026-12-19T13:29:13Z"},
	{"room", "2026-12-19T15:42:37Z", "2026-12-19T16:42:47Z"},
	{"room", "2026-12-21T08:09:48Z", "2026-12-21T08:12:38Z"},
	{"room", "2026-12-22T05:54:14Z", "2026-12-22T05:59:14Z"},
	{"room", "2026-12-22T09:59:52Z", "2026-12-22T14:17:54Z"},
	{"forgejo", "2026-12-22T11:05:14Z", "2026-12-22T11:10:14Z"},
	{"poller", "2026-12-22T11:05:46Z", "2026-12-22T11:09:46Z"},
	{"room", "2026-12-22T15:09:08Z", "2026-12-22T15:27:37Z"},
	{"room", "2026-12-22T20:10:12Z", "2026-12-22T20:13:42Z"},
	{"forgejo", "2026-12-22T21:07:14Z", "2026-12-22T21:13:14Z"},
	{"poller", "2026-12-22T21:08:46Z", "2026-12-22T21:12:46Z"},
	{"room", "2026-12-23T00:54:27Z", "2026-12-23T01:06:07Z"},
	{"room", "2026-12-23T04:10:55Z", "2026-12-23T04:33:45Z"},
	{"poller", "2026-12-27T21:53:46Z", "2026-12-27T21:57:46Z"},
	{"forgejo", "2026-12-28T18:40:14Z", "2026-12-28T18:46:14Z"},
	{"poller", "2026-12-30T04:49:46Z", "2026-12-30T04:52:46Z"},
}

// December's firings open the analysis cards "no room" on the 11th, the 19th
// and the 22nd, the poller's on the 22nd and Forgejo's on the 28th, each
// analysis ending after three days with its change merged. On the 22nd the room
// passes by its minutes: counted from 12:29, where the analysis before ended, 60
// of them are full at 13:30, and not at 13:28.
func TestDecembersFiringsOpenTheAnalysisCards(t *testing.T) {
	r := newAlertRig(t)
	ctx := context.Background()
	alertsHumanDemo(r)
	type point struct {
		at time.Time
		do func()
	}
	var points []point
	for _, f := range december {
		f := f
		fp := "fp-" + f.rule
		points = append(points, point{alertsAt(f.from), func() {
			if err := r.pg.StartFiring(ctx, alerts.Firing{Repository: demoRepo, Rule: f.rule, Fingerprint: fp, StartedAt: alertsAt(f.from)}); err != nil {
				t.Fatal(err)
			}
		}}, point{alertsAt(f.to), func() {
			if err := r.pg.EndFiring(ctx, fp, alertsAt(f.to)); err != nil {
				t.Fatal(err)
			}
		}})
	}
	for _, at := range []string{"2026-12-22T13:28:00Z", "2026-12-22T13:30:00Z"} {
		points = append(points, point{alertsAt(at), func() {}})
	}
	slices.SortStableFunc(points, func(a, b point) int { return a.at.Compare(b.at) })
	opened := map[string]time.Time{}
	var got []string
	for _, p := range points {
		for id, at := range opened {
			if end := at.Add(72 * time.Hour); !p.at.Before(end) {
				alertsEnd(r, id, "done", end)
				delete(opened, id)
			}
		}
		p.do()
		repeatsPass(r, p.at)
		for _, k := range alertsTasks(r) {
			if _, seen := opened[k.ID]; !seen && !kernel.Final(k.Status) {
				opened[k.ID] = p.at
				_, rule, _ := strings.Cut(k.Objective, "\u201c")
				rule, _, _ = strings.Cut(rule, "\u201d")
				got = append(got, rule+" "+p.at.Format("2 15:04"))
			}
		}
	}
	want := []string{"room 11 00:05", "room 19 12:29", "room 22 13:30", "poller 22 21:08", "forgejo 28 18:40"}
	if !slices.Equal(got, want) {
		t.Fatalf("the analysis cards opened at %q, want %q", got, want)
	}
}

// The bound on a project with no agents files one human card with its own text
// and no alert of its own; a firing during the analysis still files its own
// card, and the clear of that one leaves the analysis open.
func TestAFiringDuringAnAnalysisGetsItsOwnCard(t *testing.T) {
	r := newAlertRig(t)
	alertsHumanDemo(r)
	day := func(n int) string { return fmt.Sprintf("2026-12-%02dT10:00:00Z", n) }
	end := func(n int) string { return fmt.Sprintf("2026-12-%02dT10:10:00Z", n) }
	for n := 20; n < 23; n++ {
		alertsDeliver(r, sigAlert("firing", "fp", "demo-staging", day(n), alertsNeverEnds))
		repeatsPass(r, alertsAt(day(n)))
		alertsDeliver(r, sigAlert("resolved", "fp", "demo-staging", day(n), end(n)))
	}
	var analysis []kernel.Task
	for _, k := range alertsTasks(r) {
		if !kernel.Final(k.Status) {
			analysis = append(analysis, k)
		}
	}
	if len(analysis) != 1 || analysis[0].Kind != "human" {
		t.Fatalf("open cards %+v, want the one analysis, a human card", analysis)
	}
	for _, want := range []string{"The alert 5xx rate above 5 % fired 3 times in 7 days, 20 minutes in total: 2026-12-20 10:00 to 10:10 UTC, 2026-12-21 10:00 to 10:10 UTC, 2026-12-22 10:00 UTC. " +
		"Find the cause: read the cluster with `kubectl get`, `describe` and `logs`. Then make the change that removes it. If no change in a repository can, call `escalate` with one question " +
		"with a yes or no answer, the quantity and the cost in EUR. Earlier cards: "} {
		if !strings.Contains(analysis[0].Objective, want) {
			t.Errorf("the analysis lacks %q:\n%s", want, analysis[0].Objective)
		}
	}
	alertsDeliver(r, sigAlert("firing", "fp", "demo-staging", day(23), alertsNeverEnds))
	repeatsPass(r, alertsAt(day(23)))
	open := func() (ids []string) {
		for _, k := range alertsTasks(r) {
			if !kernel.Final(k.Status) {
				ids = append(ids, k.ID)
			}
		}
		return ids
	}
	if ids := open(); len(ids) != 2 {
		t.Fatalf("open cards %q after a firing during the analysis, want the analysis and the firing's own", ids)
	}
	if got := alertsHappened(r, analysis[0].ID); got != "It fired 4 times in 7 days, 30 minutes in total." {
		t.Errorf("the analysis says %q, want the later firing in its count", got)
	}
	alertsDeliver(r, sigAlert("resolved", "fp", "demo-staging", day(23), end(23)))
	if ids := open(); !slices.Equal(ids, []string{analysis[0].ID}) {
		t.Fatalf("open cards %q after the clear, want the analysis alone", ids)
	}
}

// One fault fails 15 jobs, three nights in a row. Each job passes the bound by
// itself, and one analysis card opens: the other 14 stand on it by name.
func TestFifteenFailedJobsOpenOneAnalysis(t *testing.T) {
	r := newAlertRig(t)
	ctx := context.Background()
	for night := 20; night < 23; night++ {
		for job := range 15 {
			cause := fmt.Sprintf(`{"alertname":"Job failed","k8s.object.name":"job-%02d","namespace":"demo-staging"}`, job)
			if err := r.pg.StartFiring(ctx, alerts.Firing{Repository: demoRepo, Rule: "Job failed", Cause: cause, Fingerprint: fmt.Sprintf("fp-%d-%d", night, job),
				Event: true, StartedAt: alertsAt(fmt.Sprintf("2026-12-%dT03:%02d:00Z", night, job))}); err != nil {
				t.Fatal(err)
			}
		}
		now := alertsAt(fmt.Sprintf("2026-12-%dT04:00:00Z", night))
		repeatsPass(r, now)
		repeatsPass(r, now.Add(time.Minute))
		if n, want := len(alertsTasks(r)), map[bool]int{true: 1}[night == 22]; n != want {
			t.Fatalf("%d cards after night %d, want %d", n, night, want)
		}
	}
	if k := alertsTasks(r)[0]; k.Kind != "agent" || !strings.Contains(k.Objective, "The alert Job failed fired 3 times in 7 days: ") || !strings.Contains(k.Objective, "The cause that fired: `job-00` in `demo-staging`.") {
		t.Fatalf("the analysis is %s %s, want an agent's on job-00", k.Kind, k.Objective)
	}
	named := strings.Join(alertsComments(r), "\n")
	for job := 1; job < 15; job++ {
		if name := fmt.Sprintf("`job-%02d` in `demo-staging`", job); strings.Count(named, name) != 1 {
			t.Errorf("the comments name %s %d times, want once", name, strings.Count(named, name))
		}
	}
}

// An alert that outlives its card files again 30 minutes after the card ended,
// however it ended, and again after the next card: after a merged change, and
// after an agent card that the project agent closed. A card that a human ended
// decides its alert, so that one files no more.
func TestAnAlertThatOutlivesItsCardFilesAgainUnlessAHumanEndedIt(t *testing.T) {
	for name, tc := range map[string]struct {
		human          bool
		status, closer string
		again          bool
	}{
		"a merged change":               {false, "done", "", true},
		"a failed card":                 {false, "failed", "", true},
		"closed by the project agent":   {false, "closed", kernel.ChatUser, true},
		"closed by a human":             {false, "closed", writer, false},
		"merged by a human":             {false, "done", writer, true},
		"a human's card ended by them":  {true, "closed", writer, false},
		"a human's card ended by agent": {true, "done", kernel.ChatUser, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAlertRig(t)
			ctx := context.Background()
			if tc.human {
				alertsHumanDemo(r)
			}
			a, listed := alertsFiring("fp1", "5xx rate above 5 %", "demo-staging", "demo-app", alertsFiredAt)
			alertsDeliver(r, a)
			r.signoz.SetAlerts(listed)
			ended := time.Now().UTC().Truncate(time.Second)
			want := 1
			for range 2 {
				open := ""
				for _, k := range alertsTasks(r) {
					if !kernel.Final(k.Status) {
						open = k.ID
					}
				}
				if open == "" {
					break
				}
				if tc.closer != "" {
					if _, err := r.pg.InsertIntakeEvent(ctx, kernel.IntakeEvent{TaskID: open, Kind: cases.IntakeCloseAnswer, Author: tc.closer, Body: "closed"}); err != nil {
						t.Fatal(err)
					}
				}
				alertsEnd(r, open, tc.status, ended)
				alertsSweep(r, ended.Add(30*time.Minute).Format(time.RFC3339))
				if n := len(alertsTasks(r)); n != want {
					t.Fatalf("30 minutes after the end: %d cards, want %d", n, want)
				}
				ended = ended.Add(30*time.Minute + time.Second)
				if tc.again {
					want++
				}
				alertsSweep(r, ended.Format(time.RFC3339))
				if n := len(alertsTasks(r)); n != want {
					t.Fatalf("past 30 minutes: %d cards, want %d", n, want)
				}
			}
		})
	}
}

// An alert that joined another card as the same cause is no part of that card:
// the card closes when its own alert clears, and the joined one that still fires
// files its own card 30 minutes after. No alert joins a card that ended.
func TestAJoinedAlertFilesItsOwnCardOnceTheCardEnds(t *testing.T) {
	r := newAlertRig(t)
	ctx := context.Background()
	alertsHumanDemo(r)
	first, listedFirst := alertsFiring("fp-a", "5xx rate above 5 %", "demo-staging", "demo-app", alertsFiredAt)
	second, listed := alertsFiring("fp-b", "Disk above 80 %", "demo-staging", "demo-app", alertsFiredAt)
	alertsDeliver(r, first, second)
	rows := alertsRows(r)
	a, b := alertsTask(r, rows[0].TaskID), alertsTask(r, rows[1].TaskID)
	if live, err := r.pg.MoveAlerts(ctx, b.ID, a, true, kernel.ChatUser); err != nil || !live {
		t.Fatalf("the join: %v, %v", live, err)
	}
	alertsEnd(r, b.ID, "closed", time.Now())
	if got, err := r.pg.CardAlerts(ctx, a.ID); err != nil || len(got) != 1 || got[0].Fingerprint != "fp-a" {
		t.Fatalf("the card's own alerts %+v, %v; want fp-a alone", got, err)
	}
	r.signoz.SetAlerts(listed, listedFirst)
	now := time.Now().UTC()
	alertsSweep(r, now.Add(time.Hour).Format(time.RFC3339))
	if n := len(alertsTasks(r)); n != 2 {
		t.Fatalf("%d cards while the joined card is open, want the two", n)
	}
	alertsDeliver(r, sigAlert("resolved", "fp-a", "demo-staging", alertsFiredAt, "2026-09-28T20:30:00Z"))
	if got := alertsTask(r, a.ID); got.Status != "closed" {
		t.Fatalf("the card is %s once its own alert cleared, want closed", got.Status)
	}
	r.signoz.SetAlerts(listed)
	alertsSweep(r, now.Add(time.Hour).Format(time.RFC3339))
	tasks := alertsTasks(r)
	if len(tasks) != 3 {
		t.Fatalf("%d cards an hour after the joined card ended, want a third", len(tasks))
	}
	if live, err := r.pg.MoveAlerts(ctx, tasks[2].ID, a, true, kernel.ChatUser); err != nil || live {
		t.Fatalf("a join to an ended card: %v, %v; want it refused", live, err)
	}
}

// Another series of a joined alert's rule files a card of its own: the card its
// rule joined was judged to hold the cause of the joined series alone.
func TestANewSeriesOfAJoinedRuleFilesItsOwnCard(t *testing.T) {
	r := newAlertRig(t)
	alertsHumanDemo(r)
	first, _ := alertsFiring("fp-a", "5xx rate above 5 %", "demo-staging", "demo-app", alertsFiredAt)
	second, _ := alertsFiring("fp-b", "Disk above 80 %", "demo-staging", "demo-app", alertsFiredAt)
	alertsDeliver(r, first, second)
	rows := alertsRows(r)
	a, b := alertsTask(r, rows[0].TaskID), alertsTask(r, rows[1].TaskID)
	if live, err := r.pg.MoveAlerts(context.Background(), b.ID, a, true, kernel.ChatUser); err != nil || !live {
		t.Fatalf("the join: %v, %v", live, err)
	}
	alertsEnd(r, b.ID, "closed", time.Now())
	third, _ := alertsFiring("fp-c", "Disk above 80 %", "demo-staging", "demo-app", alertsFiredAt)
	alertsDeliver(r, third)
	if rows = alertsRows(r); len(alertsTasks(r)) != 3 || rows[2].TaskID == a.ID {
		t.Fatalf("%d cards, the new series on %s; want a third card that holds it", len(alertsTasks(r)), rows[2].TaskID)
	}
}

// An analysis that ended with no change was a decision to live with the count:
// 3 firings filed it, and the next card waits for the 6th in 7 days.
func TestAnAnalysisClosedWithNoChangeComesBackAtTwiceTheCount(t *testing.T) {
	r := newAlertRig(t)
	alertsHumanDemo(r)
	now := time.Now().UTC().Truncate(time.Second)
	fire := func(day int) {
		t.Helper()
		at := now.Add(time.Duration(day) * 24 * time.Hour)
		if err := r.pg.StartFiring(context.Background(), alerts.Firing{Repository: demoRepo, Rule: "room", Fingerprint: "fp", StartedAt: at}); err != nil {
			t.Fatal(err)
		}
		if err := r.pg.EndFiring(context.Background(), "fp", at.Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		repeatsPass(r, at.Add(time.Minute))
	}
	for _, step := range []struct{ day, cards int }{{-3, 0}, {-2, 0}, {-1, 1}, {1, 1}, {2, 1}, {3, 2}} {
		fire(step.day)
		tasks := alertsTasks(r)
		if len(tasks) != step.cards {
			t.Fatalf("day %d: %d analysis cards, want %d", step.day, len(tasks), step.cards)
		}
		if step.day == -1 {
			alertsEnd(r, tasks[0].ID, "closed", now)
		}
	}
}
