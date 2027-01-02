package intake_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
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
	const facts = "The alert \"5xx rate above 5 %\" fired in 3 episodes in 7 days, 20 minutes in total. An episode is one firing, or several less than an hour apart. " +
		"The firings: 2026-12-20 10:00 to 10:10 UTC, 2026-12-21 10:00 to 10:10 UTC, 2026-12-22 10:00 UTC. Cards that this alert got in these 7 days: "
	if text := analysis[0].Objective; !strings.Contains(text, facts) || strings.Contains(text, "escalate") || strings.Contains(text, "kubectl") {
		t.Errorf("the analysis for the project agent says:\n%s\nwant the facts %q and no task of an agent's card", text, facts)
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
	if got := alertsHappened(r, analysis[0].ID); got != "It fired in 4 episodes in 7 days, 30 minutes in total." {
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
	if k := alertsTasks(r)[0]; k.Kind != "agent" || !strings.Contains(k.Objective, "The alert \"Job failed\" fired in 3 episodes in 7 days. An episode ") || !strings.Contains(k.Objective, factoryd.AnalysisTask) || !strings.Contains(k.Objective, "The cause that fired: `job-00` in `demo-staging`.") {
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
		"a human's card, issue closed, no answer": {true, "done", "", true},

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
				if tc.human && tc.closer == "" {
					// as the close of its issue on Forgejo judges the rows
					if err := r.pg.JudgeTaskAlerts(ctx, open, alerts.AlertSigNoz, alerts.VerdictReal, writer); err != nil {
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

// An analysis that a human's answer ended with no change was a decision to live
// with the count: 3 firings filed it, and the next card waits for the 6th in 7
// days. One that the project agent ended decided nothing: the firings count from
// its end, and the 3rd after it files the next card.
func TestOnlyAHumansEndOfAnAnalysisDoublesTheBound(t *testing.T) {
	for closer, want := range map[string]map[int]int{
		writer:          {-6: 0, -5: 0, -4: 1, 1: 1, 2: 1, 3: 1, 4: 1, 5: 1, 6: 2},
		kernel.ChatUser: {-6: 0, -5: 0, -4: 1, 1: 1, 2: 1, 3: 2},
	} {
		t.Run(closer, func(t *testing.T) {
			r := newAlertRig(t)
			ctx := context.Background()
			alertsHumanDemo(r)
			now := time.Now().UTC().Truncate(time.Second)
			for _, day := range slices.Sorted(maps.Keys(want)) {
				at := now.Add(time.Duration(day) * 24 * time.Hour)
				if err := r.pg.StartFiring(ctx, alerts.Firing{Repository: demoRepo, Rule: "room", Fingerprint: "fp", StartedAt: at}); err != nil {
					t.Fatal(err)
				}
				if err := r.pg.EndFiring(ctx, "fp", at.Add(time.Minute)); err != nil {
					t.Fatal(err)
				}
				repeatsPass(r, at.Add(time.Minute))
				tasks := alertsTasks(r)
				if len(tasks) != want[day] {
					t.Fatalf("day %d: %d analysis cards, want %d", day, len(tasks), want[day])
				}
				if day == -4 {
					if _, err := r.pg.InsertIntakeEvent(ctx, kernel.IntakeEvent{TaskID: tasks[0].ID, Kind: cases.IntakeCloseAnswer, Author: closer, Body: "closed"}); err != nil {
						t.Fatal(err)
					}
					alertsEnd(r, tasks[0].ID, "closed", now)
				}
			}
		})
	}
}

// A rule that flaps gets one card in an episode: it fires 6 times, 3 minutes
// apart, one minute each. The first firing files a card that its clear ends, and
// each later one waits 15 minutes for its own clear. All 6 count. A firing that
// stands past the 15 minutes files the second card.
func TestARuleThatFlapsFilesOneCard(t *testing.T) {
	r := newAlertRig(t)
	alertsHumanDemo(r)
	start := time.Now().UTC().Truncate(time.Second)
	stamp := func(minute int) string { return start.Add(time.Duration(minute) * time.Minute).Format(time.RFC3339) }
	for i := range 6 {
		alertsDeliver(r, sigAlert("firing", "fp", "demo-staging", stamp(3*i), alertsNeverEnds))
		alertsDeliver(r, sigAlert("resolved", "fp", "demo-staging", stamp(3*i), stamp(3*i+1)))
	}
	if cards, fired := alertsTasks(r), repeatsFirings(r); len(cards) != 1 || cards[0].Status != "closed" || len(fired) != 6 {
		t.Fatalf("%d firings and the cards %+v, want 6 and one card that the first clear ended", len(fired), cards)
	}
	a, listed := alertsFiring("fp", "5xx rate above 5 %", "demo-staging", "demo-app", stamp(18))
	alertsDeliver(r, a)
	r.signoz.SetAlerts(listed)
	alertsSweep(r, stamp(32))
	if n := len(alertsTasks(r)); n != 1 {
		t.Fatalf("14 minutes into the last firing: %d cards, want 1", n)
	}
	alertsSweep(r, stamp(33))
	if n := len(alertsTasks(r)); n != 2 {
		t.Fatalf("15 minutes into the last firing: %d cards, want 2", n)
	}
}

// A card filed again names the cards before it and how each ended. Two agent
// cards ended and the alert still fires from the same start, so the third card is
// a human's and says so.
func TestTheSecondRefileOfOneStartIsAHumansCard(t *testing.T) {
	r := newAlertRig(t)
	a, listed := alertsFiring("fp1", "5xx rate above 5 %", "demo-staging", "demo-app", alertsFiredAt)
	alertsDeliver(r, a)
	r.signoz.SetAlerts(listed)
	ended := time.Now().UTC().Truncate(time.Second)
	lines := ""
	for i, status := range []string{"done", "failed"} {
		k := alertsTasks(r)[i]
		if k.Kind != "agent" {
			t.Fatalf("card %d is a %s's, want an agent's", i+1, k.Kind)
		}
		alertsEnd(r, k.ID, status, ended)
		lines += fmt.Sprintf("- Card #%d ended %s at %s\n", k.IssueNumber, status, ended.Format(time.RFC3339))
		ended = ended.Add(31 * time.Minute)
		alertsSweep(r, ended.Format(time.RFC3339))
		next := alertsTasks(r)[i+1]
		if want := "The alert still fires from the same start, so the cards before this one did not remove its cause:\n" + lines; !strings.Contains(next.Objective, want) {
			t.Fatalf("card %d says:\n%s\nwant %q", i+2, next.Objective, want)
		}
	}
	last := alertsTasks(r)[2]
	if want := "2 agent cards ended and did not stop it."; last.Kind != "human" || !strings.Contains(last.Why, want) {
		t.Fatalf("the third card is a %s's, because %q; want a human's that says %q", last.Kind, last.Why, want)
	}
}

// A card of the code before, which a human had commented on, stays open though
// its alert cleared: no clear comes again. The first pass ends it with both
// times. A card whose alert fires stays, and so does an event's.
func TestThePassEndsACardWhoseAlertClearedBefore(t *testing.T) {
	r := newAlertRig(t)
	ctx := context.Background()
	alertsHumanDemo(r)
	event, _ := alertsFiring("fp-event", "Claim lost", "demo-staging", "demo-app", "2026-12-22T14:00:00Z", "event", "true")
	alertsDeliver(r, sigAlert("firing", "fp-old", "demo-staging", "2026-12-22T14:00:00Z", alertsNeverEnds), sigAlert("firing", "fp-fires", "demo-prod", "2026-12-22T14:00:00Z", alertsNeverEnds), event)
	cards := map[string]string{}
	for _, row := range alertsRows(r) {
		cards[row.Fingerprint] = row.TaskID
		if row.Fingerprint == "fp-fires" {
			continue
		}
		if err := r.pg.MergeAlertDetail(ctx, row.ID, map[string]any{"resolved_at": "2026-12-22T14:30:00Z"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.pg.DB().ExecContext(ctx, `UPDATE cases SET status = 'at_human', owner_rung = 3, next_wake_at = NULL WHERE task_id = $1`, cards["fp-old"]); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := r.alerts.ClearPass(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := alertsTask(r, cards["fp-old"]); got.Status != "closed" || got.ClosingReason != "The alert fired from 2026-12-22T14:00:00Z until 2026-12-22T14:30:00Z." {
		t.Errorf("the old card is %s for %q, want it closed with both times", got.Status, got.ClosingReason)
	}
	for _, fp := range []string{"fp-fires", "fp-event"} {
		if got := alertsTask(r, cards[fp]); kernel.Final(got.Status) {
			t.Errorf("the card of %s is %s, want it open", fp, got.Status)
		}
	}
}

// A clear that Forgejo did not take is finished later: the card ends in the
// store with the close that its issue is owed, whether Forgejo is down or
// factoryd stops right after that write. Once Forgejo answers, the heal pass
// closes the issue with one comment that holds both times and the label of the
// end. A second pass, and SigNoz's second delivery of the clear, add nothing.
func TestAClearThatForgejoDidNotTakeIsFinishedLater(t *testing.T) {
	const note = "The alert fired from 2026-12-22T14:00:00Z until 2026-12-22T14:30:00Z. The card closes."
	for _, how := range []string{"Forgejo is down", "factoryd stops"} {
		t.Run(how, func(t *testing.T) {
			r := newAlertRig(t)
			ctx := context.Background()
			alertsHumanDemo(r)
			alertsDeliver(r, sigAlert("firing", "fp", "demo-staging", "2026-12-22T14:00:00Z", alertsNeverEnds))
			id := alertsTasks(r)[0].ID
			is := r.fj.AddIssue(demoRepo, r.fj.BotUser, "An alert", "x", "state/waiting-human")
			if _, err := r.pg.DB().ExecContext(ctx, `UPDATE tasks SET issue_number = $2, status = 'waiting-human' WHERE id = $1`, id, is.Number); err != nil {
				t.Fatal(err)
			}
			cleared := sigAlert("resolved", "fp", "demo-staging", "2026-12-22T14:00:00Z", "2026-12-22T14:30:00Z")
			if how == "Forgejo is down" {
				const issues = "/api/v1/repos/" + demoRepo + "/issues/"
				r.fj.Fail(issues, 502, "down")
				r.postAlerts(cleared)
				r.fj.Unhandle(issues)
			} else if err := r.pg.CloseClearedCard(ctx, id, note); err != nil {
				t.Fatal(err)
			}
			read := func() (state string, labels, said []string) {
				r.fj.Edit(func() {
					state, labels = is.State, slices.Clone(is.Labels)
					for _, c := range is.Comments {
						said = append(said, c.Body)
					}
				})
				return state, labels, said
			}
			if state, _, said := read(); alertsTask(r, id).Status != "closed" || state != "open" || len(said) != 0 {
				t.Fatalf("before the heal the card is %s, the issue %s with %q; want the card closed and the issue untouched", alertsTask(r, id).Status, state, said)
			}
			if _, err := r.pg.DB().ExecContext(ctx, `UPDATE intake_events SET created_at = created_at - interval '3 minutes' WHERE task_id = $1`, id); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := r.in.HealFactoryCloses(ctx); err != nil {
					t.Fatal(err)
				}
				alertsDeliver(r, cleared)
			}
			state, labels, said := read()
			if state != "closed" || !slices.Equal(said, []string{note}) || !slices.Equal(labels, []string{"state/closed"}) {
				t.Errorf("the issue is %s with the labels %q and the comments %q; want it closed, state/closed and %q once", state, labels, said, note)
			}
			owed := 0
			for _, e := range eventsRecorded(t, r.rig, id) {
				if e.Kind == cases.IntakeFactoryClosed {
					owed++
				}
			}
			if owed != 1 {
				t.Errorf("%d records of the close, want one", owed)
			}
		})
	}
}
