package intake_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// alertsHumanDemo makes demo-app a project that runs no agents, so its
// alerts file human cards.
func alertsHumanDemo(r *alertRig) {
	r.t.Helper()
	demo := r.tree.Projects["demo-app"]
	demo.Agents = policy.AgentsNone
	r.tree.Projects["demo-app"] = demo
	r.setPolicy(r.tree)
}

// alertsFirings are the firings counted on card id's human card case and
// the newest one's start.
func alertsFirings(r *alertRig, id string) (float64, string) {
	r.t.Helper()
	cs, err := r.pg.CasesOf(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	for i := len(cs) - 1; i >= 0; i-- {
		if cs[i].Kind == casekinds.CaseHumanCard {
			n, _ := cs[i].Facts["firings"].(float64)
			last, _ := cs[i].Facts["last_fired"].(string)
			return n, last
		}
	}
	r.t.Fatalf("card %s has no human card case", id)
	return 0, ""
}

// alertsHappened is the story line of card id's human card case.
func alertsHappened(r *alertRig, id string) string {
	r.t.Helper()
	cs, err := r.pg.CasesOf(context.Background(), id)
	if err != nil || len(cs) == 0 {
		r.t.Fatalf("the cases of %s: %v", id, err)
	}
	s, _ := cs[len(cs)-1].Facts["happened"].(string)
	return s
}

// Four failed runs of one CronJob, ten minutes apart, each with its own
// fingerprint, file one human card: the first files it, and the three
// later ones join it, so its case counts 4 firings, the last at 14:52:33,
// and the card's story says so. No second card opens, so no second
// judgment; a failed run of another CronJob files its own.
func TestTheFailedRunsOfOneCronJobJoinOneCard(t *testing.T) {
	r := newAlertRig(t)
	alertsHumanDemo(r)
	starts := []string{"2026-12-22T14:22:33Z", "2026-12-22T14:32:33Z", "2026-12-22T14:42:33Z", "2026-12-22T14:52:33Z"}
	for i, s := range starts {
		a, _ := alertsFiring(fmt.Sprintf("fp-job-%d", i), "Job failed", "demo-staging", "demo-app", s,
			"event", "true", "k8s.object.name", fmt.Sprintf("signoz-objects-299658%d0", i+1))
		alertsDeliver(r, a)
	}
	tasks := alertsTasks(r)
	if len(tasks) != 1 || tasks[0].Kind != "human" {
		t.Fatalf("%d cards %+v, want one human card", len(tasks), tasks)
	}
	rows := alertsRows(r)
	if len(rows) != 4 {
		t.Fatalf("%d alerts rows, want 4", len(rows))
	}
	for _, row := range rows {
		if row.TaskID != tasks[0].ID {
			t.Fatalf("row %s names card %s, want %s", row.Fingerprint, row.TaskID, tasks[0].ID)
		}
	}
	if n, last := alertsFirings(r, tasks[0].ID); n != 4 || last != starts[3] {
		t.Fatalf("the case counts %v firings, the last %q; want 4 and %s", n, last, starts[3])
	}
	if happened := alertsHappened(r, tasks[0].ID); !strings.Contains(happened, "It fired 4 times, the last at "+starts[3]+".") {
		t.Fatalf("the card's story %q, want it to count the 4 firings", happened)
	}
	other, _ := alertsFiring("fp-job-other", "Job failed", "demo-staging", "demo-app", starts[3],
		"event", "true", "k8s.object.name", "sessions-bucket-29965840")
	alertsDeliver(r, other)
	if n := len(alertsTasks(r)); n != 2 {
		t.Fatalf("another CronJob's failure: %d cards, want 2", n)
	}
}

// A CronJob's run fails and its case ends. The next day's run fails too and
// files a new card. Its case carries the note when Noted ended the first case
// a day before, and nothing when that note is 8 days old, when another answer
// ended the case, or when the first failure was another CronJob's or in
// another namespace.
func TestAnAlertThatReturnsAfterANoteCarriesTheNote(t *testing.T) {
	const day, note = 24 * time.Hour, "Noted. The dump outgrew its bound of 5 GB."
	for name, tc := range map[string]struct {
		namespace, job, action string
		ago                    time.Duration
		carries                bool
	}{
		"a day ago":         {"demo-staging", "dump-29965810", cases.AnswerNoted, day, true},
		"8 days ago":        {"demo-staging", "dump-29965810", cases.AnswerNoted, 8 * day, false},
		"another answer":    {"demo-staging", "dump-29965810", cases.ActClose, day, false},
		"another CronJob":   {"demo-staging", "backup-29965810", cases.AnswerNoted, day, false},
		"another namespace": {"demo-prod", "dump-29965810", cases.AnswerNoted, day, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newAlertRig(t)
			ctx := context.Background()
			alertsHumanDemo(r)
			first, _ := alertsFiring("fp-job-0", "Job failed", tc.namespace, "demo-app", "2026-12-22T03:12:00Z", "event", "true", "k8s.object.name", tc.job)
			alertsDeliver(r, first)
			card := alertsTasks(r)[0]
			open, err := r.pg.OpenCasesOf(ctx, card.ID)
			if err != nil || len(open) != 1 {
				t.Fatalf("the open cases of %s: %+v, %v; want one", card.ID, open, err)
			}
			if err := r.pg.ResolveCase(ctx, open[0].ID, cases.CaseResolution{By: kernel.ChatUser, Rung: 2, Action: tc.action, Reason: note}, nil, nil, nil); err != nil {
				t.Fatal(err)
			}
			noted := time.Now().Add(-tc.ago).UTC().Truncate(time.Second)
			if _, err := r.pg.DB().ExecContext(ctx, `UPDATE cases SET resolved_at = $2 WHERE id = $1`, open[0].ID, noted); err != nil {
				t.Fatal(err)
			}
			alertsEnd(r, card.ID, "done", time.Now())

			again, _ := alertsFiring("fp-job-1", "Job failed", "demo-staging", "demo-app", "2026-12-23T03:12:00Z", "event", "true", "k8s.object.name", "dump-29967250")
			alertsDeliver(r, again)
			var second kernel.Task
			for _, task := range alertsTasks(r) {
				if task.ID != card.ID {
					second = task
				}
			}
			if second.ID == "" {
				t.Fatal("the second failure filed no card")
			}
			got, _ := alertsCaseFacts(r, second.ID)[factoryd.EarlierNoteFact].(map[string]any)
			if !tc.carries {
				if got != nil {
					t.Fatalf("the case carries %v, want no note", got)
				}
				return
			}
			if got["at"] != noted.Format(time.RFC3339) || got["reason"] != note {
				t.Fatalf("the case carries %v, want the note of %s", got, noted)
			}
		})
	}
}

// A rule that clears joins the human card of its last firing while it comes
// back sooner than its episode lasted. It fires from 14:00 to 14:30 and its
// card closes; a firing at 14:40, ten minutes after the clear, joins that
// card (2 firings) and files nothing. That firing clears at 14:50, so it
// lasted 10 minutes, and a firing at 16:00, 70 minutes after, files a new
// card.
func TestAFiringSoonAfterItsClearJoinsTheClosedCard(t *testing.T) {
	r := newAlertRig(t)
	alertsHumanDemo(r)
	alertsDeliver(r, sigAlert("firing", "fp-room", "demo-staging", "2026-12-22T14:00:00Z", alertsNeverEnds))
	alertsDeliver(r, sigAlert("resolved", "fp-room", "demo-staging", "2026-12-22T14:00:00Z", "2026-12-22T14:30:00Z"))
	card := alertsTasks(r)[0]
	alertsEnd(r, card.ID, "closed", time.Now())
	alertsDeliver(r, sigAlert("firing", "fp-room", "demo-staging", "2026-12-22T14:40:00Z", alertsNeverEnds))
	if tasks := alertsTasks(r); len(tasks) != 1 {
		t.Fatalf("the firing ten minutes after the clear: %d cards, want the one", len(tasks))
	}
	if n, last := alertsFirings(r, card.ID); n != 2 || last != "2026-12-22T14:40:00Z" {
		t.Fatalf("the case counts %v firings, the last %q; want 2 and 14:40", n, last)
	}
	alertsDeliver(r, sigAlert("resolved", "fp-room", "demo-staging", "2026-12-22T14:40:00Z", "2026-12-22T14:50:00Z"))
	alertsDeliver(r, sigAlert("firing", "fp-room", "demo-staging", "2026-12-22T16:00:00Z", alertsNeverEnds))
	if tasks := alertsTasks(r); len(tasks) != 2 || tasks[1].ID == card.ID {
		t.Fatalf("the firing 70 minutes after a 50-minute episode: %d cards, want a new one", len(tasks))
	}
}

// The window is the last firing's, not the flapping's whole: a rule fires
// from 00:00 to 10:00 and its card closes; a firing at 19:00, 9 hours
// after the clear, joins it, and the judge of a part's move still sees it
// fire. It clears at 19:10, so it lasted 10 minutes, and a firing the next
// day at 14:00 files a new card.
func TestAFiringADayAfterAFlappingRuleFilesANewCard(t *testing.T) {
	r := newAlertRig(t)
	alertsHumanDemo(r)
	alertsDeliver(r, sigAlert("firing", "fp-room", "demo-staging", "2026-12-20T00:00:00Z", alertsNeverEnds))
	alertsDeliver(r, sigAlert("resolved", "fp-room", "demo-staging", "2026-12-20T00:00:00Z", "2026-12-20T10:00:00Z"))
	card := alertsTasks(r)[0]
	alertsEnd(r, card.ID, "closed", time.Now())
	alertsDeliver(r, sigAlert("firing", "fp-room", "demo-staging", "2026-12-20T19:00:00Z", alertsNeverEnds))
	if tasks := alertsTasks(r); len(tasks) != 1 {
		t.Fatalf("the firing 9 hours after a 10-hour firing: %d cards, want the one", len(tasks))
	}
	since, _ := time.Parse(time.RFC3339, "2026-12-20T18:00:00Z")
	fired, err := factoryd.PlatformAlertsSince(context.Background(), r.pg, []string{"demo-staging"}, since, time.Now())
	if err != nil || len(fired) != 1 || fired[0].Detail["starts_at"] != "2026-12-20T19:00:00Z" {
		t.Fatalf("the judge's alerts since 18:00 = %+v, %v; want the joined 19:00 firing", fired, err)
	}
	alertsDeliver(r, sigAlert("resolved", "fp-room", "demo-staging", "2026-12-20T19:00:00Z", "2026-12-20T19:10:00Z"))
	alertsDeliver(r, sigAlert("firing", "fp-room", "demo-staging", "2026-12-21T14:00:00Z", alertsNeverEnds))
	if tasks := alertsTasks(r); len(tasks) != 2 || tasks[1].ID == card.ID {
		t.Fatalf("the firing a day after a 10-minute firing: %d cards, want a new one", len(tasks))
	}
}

// alertsPoller is a firing or resolve of the rule "Chain poller stopped" in
// demo-staging on the poller of repository, a series of its own.
func alertsPoller(status, fingerprint, repository, startsAt, endsAt string) map[string]any {
	a := sigAlert(status, fingerprint, "demo-staging", startsAt, endsAt)
	l := a["labels"].(map[string]string)
	l["alertname"], l["ruleId"], l["repository"] = "Chain poller stopped", "r-poll", repository
	return a
}

// alertsCaseFacts are the facts of card id's newest case.
func alertsCaseFacts(r *alertRig, id string) map[string]any {
	r.t.Helper()
	cs, err := r.pg.CasesOf(context.Background(), id)
	if err != nil || len(cs) == 0 {
		r.t.Fatalf("the cases of %s: %v", id, err)
	}
	return cs[len(cs)-1].Facts
}

// One stall, one card: the rule "Chain poller stopped" fires on four
// series, the pollers of four repositories, each with its own fingerprint.
// The first files a human card, the three others join it as series, not
// as firings, and the card's story names all four under the one headline.
// A fifth series that starts while the card is open joins it too. The card
// stays while one series fires, its story saying which; once the last one
// clears, the card closes itself with when the rule fired and when it
// cleared, and every series' row is judged.
func TestTheSeriesOfOneRuleAreOneCardThatClearsWithTheLast(t *testing.T) {
	r := newAlertRig(t)
	alertsHumanDemo(r)
	repos := []string{"loadtest/loadtest", "sf/ai-software-factory-code", "sf/ai-software-factory-infra", "whiteboard/whiteboard"}
	for i, repo := range repos {
		alertsDeliver(r, alertsPoller("firing", fmt.Sprintf("fp-poll-%d", i), repo, "2026-12-22T21:08:46Z", alertsNeverEnds))
	}
	tasks := alertsTasks(r)
	if len(tasks) != 1 || tasks[0].Kind != "human" {
		t.Fatalf("%d cards %+v, want one human card", len(tasks), tasks)
	}
	card := tasks[0]
	for _, row := range alertsRows(r) {
		if row.TaskID != card.ID {
			t.Fatalf("row %s names card %s, want %s", row.Fingerprint, row.TaskID, card.ID)
		}
	}
	const ask = "SigNoz fires the alert \u201cChain poller stopped\u201d on demo-staging"
	facts := alertsCaseFacts(r, card.ID)
	if facts["ask"] != ask || facts["firings"] != nil || facts["happened"] != "It has fired since 22 December at 21:08 UTC on 4 series: repository=loadtest/loadtest, "+
		"repository=sf/ai-software-factory-code, repository=sf/ai-software-factory-infra, repository=whiteboard/whiteboard." {
		t.Fatalf("the card's case %+v, want the one headline, no firing counted and the four series named", facts)
	}
	alertsDeliver(r, alertsPoller("firing", "fp-poll-4", "demo-app/demo-app", "2026-12-22T21:10:00Z", alertsNeverEnds))
	if n := len(alertsTasks(r)); n != 1 {
		t.Fatalf("a fifth series: %d cards, want the one", n)
	}
	for i, repo := range repos {
		alertsDeliver(r, alertsPoller("resolved", fmt.Sprintf("fp-poll-%d", i), repo, "2026-12-22T21:08:46Z", "2026-12-22T21:12:46Z"))
	}
	facts = alertsCaseFacts(r, card.ID)
	if got := alertsTask(r, card.ID); kernel.Final(got.Status) || facts["ask"] != ask ||
		facts["happened"] != "It has fired since 22 December at 21:10 UTC on 1 of 5 series: repository=demo-app/demo-app; "+
			"repository=loadtest/loadtest cleared at 22 December at 21:12 UTC; repository=sf/ai-software-factory-code cleared at 22 December at 21:12 UTC; "+
			"repository=sf/ai-software-factory-infra cleared at 22 December at 21:12 UTC; repository=whiteboard/whiteboard cleared at 22 December at 21:12 UTC." {
		t.Fatalf("four of five series cleared: card %s, case %+v; want it open on the one series that fires", got.Status, facts)
	}
	alertsDeliver(r, alertsPoller("resolved", "fp-poll-4", "demo-app/demo-app", "2026-12-22T21:10:00Z", "2026-12-22T21:13:30Z"))
	got := alertsTask(r, card.ID)
	if got.Status != "closed" || got.ClosingReason != "The alert fired on 5 series from 2026-12-22T21:08:46Z until 2026-12-22T21:13:30Z." {
		t.Fatalf("the last series cleared: card %s for %q, want closed with when it fired and cleared", got.Status, got.ClosingReason)
	}
	for _, row := range alertsRows(r) {
		if row.Verdict != alerts.VerdictUnjudged {
			t.Fatalf("row %s judged %q, want every series unjudged by factoryd", row.Fingerprint, row.Verdict)
		}
	}
	if n := len(alertsTasks(r)); n != 1 {
		t.Fatalf("%d cards after the clear, want the one", n)
	}
}

// An alert that clears while its card waits untouched closes the card at
// its resolve, whatever raised it: SigNoz's 5xx rule on demo-staging fires
// at 14:00 and clears at 14:04, and factoryd's own runner alert fires at
// 14:00 and clears at the poll of 14:05 that sees a runner pod run. Each
// card closes with when its alert fired and when it cleared, so no card
// asks a human about an alert that is gone. A card a person touched stays
// open and says that its alert cleared.
func TestAnAlertThatClearsClosesItsUntouchedCardWhateverRaisedIt(t *testing.T) {
	r := newAlertRig(t)
	ctx := context.Background()
	alertsHumanDemo(r)
	alertsDeliver(r, sigAlert("firing", "fp-quiet", "demo-staging", "2026-12-22T14:00:00Z", alertsNeverEnds),
		sigAlert("firing", "fp-touched", "demo-prod", "2026-12-22T14:00:00Z", alertsNeverEnds))
	hold := chain.RunnerHold{Key: "no-room", Words: "no node has room for them", At: alertsAt("2026-12-22T14:00:00Z"), Lines: []string{"job 7 gets no runner pod"}}
	if err := r.alerts.RunnerPass(ctx, []chain.RunnerHold{hold}, false, alertsAt("2026-12-22T14:00:00Z")); err != nil {
		t.Fatal(err)
	}
	cards := map[string]kernel.Task{}
	for _, row := range alertsRows(r) {
		cards[row.Fingerprint] = alertsTask(r, row.TaskID)
	}
	if len(cards) != 3 {
		t.Fatalf("cards %+v, want one per alert", cards)
	}
	if _, err := r.pg.InsertIntakeEvent(ctx, kernel.IntakeEvent{TaskID: cards["fp-touched"].ID, Kind: "comment", Author: writer, Body: "Looking."}); err != nil {
		t.Fatal(err)
	}
	alertsDeliver(r, sigAlert("resolved", "fp-quiet", "demo-staging", "2026-12-22T14:00:00Z", "2026-12-22T14:04:00Z"),
		sigAlert("resolved", "fp-touched", "demo-prod", "2026-12-22T14:00:00Z", "2026-12-22T14:04:00Z"))
	if err := r.alerts.RunnerPass(ctx, nil, true, alertsAt("2026-12-22T14:05:00Z")); err != nil {
		t.Fatal(err)
	}
	for fp, want := range map[string]string{
		"fp-quiet":   "The alert fired from 2026-12-22T14:00:00Z until 2026-12-22T14:04:00Z.",
		"ci/no-room": "The alert fired from 2026-12-22T14:00:00Z until 2026-12-22T14:05:00Z.",
	} {
		if got := alertsTask(r, cards[fp].ID); got.Status != "closed" || got.ClosingReason != want {
			t.Errorf("%s's untouched card %s for %q, want closed for %q", fp, got.Status, got.ClosingReason, want)
		}
	}
	touched := alertsTask(r, cards["fp-touched"].ID)
	facts := alertsCaseFacts(r, touched.ID)
	if kernel.Final(touched.Status) || facts["ask"] != "SigNoz cleared the alert \u201c5xx rate above 5 %\u201d on demo-prod" ||
		facts["happened"] != "It fired from 22 December at 14:00 UTC until 22 December at 14:04 UTC." {
		t.Fatalf("the touched card %s, case %+v; want it open, saying its alert cleared", touched.Status, facts)
	}
}

// A series that cleared and fires again fires on the card's story: the
// poller of loadtest stalls at 21:00, whiteboard's at 21:01, loadtest's
// clears at 21:05 and stalls again at 21:10. The story then names both
// series as firing since 21:01, the earliest start of a series that
// fires, and counts loadtest's second firing.
func TestASeriesThatFiresAgainFiresOnItsCardsStory(t *testing.T) {
	r := newAlertRig(t)
	alertsHumanDemo(r)
	alertsDeliver(r, alertsPoller("firing", "fp-poll-0", "loadtest/loadtest", "2026-12-22T21:00:00Z", alertsNeverEnds))
	alertsDeliver(r, alertsPoller("firing", "fp-poll-1", "whiteboard/whiteboard", "2026-12-22T21:01:00Z", alertsNeverEnds))
	alertsDeliver(r, alertsPoller("resolved", "fp-poll-0", "loadtest/loadtest", "2026-12-22T21:00:00Z", "2026-12-22T21:05:00Z"))
	card := alertsTasks(r)[0]
	if got := alertsHappened(r, card.ID); got != "It has fired since 22 December at 21:01 UTC on 1 of 2 series: repository=whiteboard/whiteboard; "+
		"repository=loadtest/loadtest cleared at 22 December at 21:05 UTC." {
		t.Fatalf("one of two series cleared: the story %q", got)
	}
	alertsDeliver(r, alertsPoller("firing", "fp-poll-0", "loadtest/loadtest", "2026-12-22T21:10:00Z", alertsNeverEnds))
	if n := len(alertsTasks(r)); n != 1 {
		t.Fatalf("the series fired again: %d cards, want the one", n)
	}
	if got := alertsHappened(r, card.ID); got != "It has fired since 22 December at 21:01 UTC on 2 series: repository=loadtest/loadtest, repository=whiteboard/whiteboard. "+
		"It fired 2 times, the last at 2026-12-22T21:10:00Z." {
		t.Fatalf("the cleared series fired again: the story %q, want both series firing", got)
	}
}

// A firing that joins a card that ended stays that card's: it fires from
// 04:10:55, its card is done at 04:14:28, it clears at 04:33:45, and a
// firing at 04:43:45, ten minutes after the clear, joins the card. Its
// redelivery, hours after the card ended, files no second card, since it
// started after the card ended, and its row is unjudged at once, since the
// card's end judged the card's alerts before it joined.
func TestAFiringThatJoinsAnEndedCardIsNotFiledAgainAndIsUnjudged(t *testing.T) {
	r := newAlertRig(t)
	alertsHumanDemo(r)
	alertsDeliver(r, sigAlert("firing", "fp-room", "demo-staging", "2026-12-23T04:10:55Z", alertsNeverEnds))
	card := alertsTasks(r)[0]
	alertsEnd(r, card.ID, "done", alertsAt("2026-12-23T04:14:28Z"))
	alertsDeliver(r, sigAlert("resolved", "fp-room", "demo-staging", "2026-12-23T04:10:55Z", "2026-12-23T04:33:45Z"))
	again := sigAlert("firing", "fp-room", "demo-staging", "2026-12-23T04:43:45Z", alertsNeverEnds)
	alertsDeliver(r, again)
	alertsDeliver(r, again)
	if tasks := alertsTasks(r); len(tasks) != 1 {
		t.Fatalf("%d cards %+v, want the one", len(tasks), tasks)
	}
	rows := alertsRows(r)
	if len(rows) != 2 || rows[1].TaskID != card.ID || rows[1].Verdict != alerts.VerdictUnjudged || rows[1].ResolvedBy != kernel.FactoryDecider {
		t.Fatalf("rows %+v, want the joined firing on %s unjudged by factoryd", rows, card.ID)
	}
}

// A cause of the CI spawner with an action of its own says that one on its
// card; a cause with none says the alert's.
func TestARunnerAlertSaysTheActionOfItsCause(t *testing.T) {
	r := newAlertRig(t)
	at := alertsAt("2026-12-22T14:00:00Z")
	holds := []chain.RunnerHold{
		{Key: "main-queue", Words: "main waits", Action: "give the nodes more room", At: at, Lines: []string{"job 7"}},
		{Key: "no-room", Words: "no node has room for them", At: at, Lines: []string{"job 8"}},
	}
	if err := r.alerts.RunnerPass(t.Context(), holds, false, at); err != nil {
		t.Fatal(err)
	}
	const own, common = "give the nodes more room", "fix what the runner pods wait on"
	rows := alertsRows(r)
	if len(rows) != 2 {
		t.Fatalf("alerts %+v, want two", rows)
	}
	for _, row := range rows {
		text := alertsTask(r, row.TaskID).Objective
		if queue := row.Fingerprint == "ci/main-queue"; strings.Contains(text, own) != queue || strings.Contains(text, common) == queue {
			t.Errorf("the card of %s says:\n%s", row.Fingerprint, text)
		}
	}
}

// Two projects left the configuration at 13:00 and their rows stay. At 13:59
// neither has an alert. At 14:00 each files one human card in the factory's
// namespace, with its removal job, and an hour later no second one. Once one
// row is gone, its card closes and the other's stays. No such alert counts
// against a roll that went live before it, and one on the pods that factoryd
// cannot make does.
func TestAProjectWithoutAFileHoldsOneCardUntilItsRowIsGone(t *testing.T) {
	r := newAlertRig(t)
	live, left := time.Now(), alertsAt("2026-12-22T13:00:00Z")
	for _, at := range []string{"2026-12-22T13:59:00Z", "2026-12-22T14:00:00Z", "2026-12-22T15:00:00Z"} {
		if err := r.alerts.ProjectPass(t.Context(), map[string]time.Time{"old-a": left, "old-b": left}, alertsAt(at)); err != nil {
			t.Fatal(err)
		}
		if n := len(alertsTasks(r)); at == "2026-12-22T13:59:00Z" && n != 0 {
			t.Fatalf("%d cards 59 minutes after the files left, want none", n)
		}
	}
	if counted, err := factoryd.PlatformAlertsSince(t.Context(), r.pg, []string{factoryNamespace}, live.Add(-time.Minute), live.Add(time.Hour)); err != nil || len(counted) != 0 {
		t.Fatalf("the roll's watch counts %+v, %v; want none", counted, err)
	}
	cards := map[string]string{}
	for _, row := range alertsRows(r) {
		cards[row.Fingerprint] = row.TaskID
	}
	if n := len(alertsTasks(r)); n != 2 || len(cards) != 2 {
		t.Fatalf("%d cards for the alerts %v, want one each for the two projects", n, cards)
	}
	for name, id := range map[string]string{"old-a": cards["project/old-a"], "old-b": cards["project/old-b"]} {
		card := alertsTask(r, id)
		if card.Kind != "human" || card.Repository != codeRepo || !strings.Contains(card.Objective, "Project "+name+" left the configuration and was not removed") ||
			!strings.Contains(card.Objective, "`factoryd remove-project "+name+"`") || !strings.Contains(card.Objective, "docs/manual/console.md") {
			t.Errorf("%s's card %s on %s says:\n%s\nwant a human card on %s that names the state and the job", name, card.Kind, card.Repository, card.Objective, codeRepo)
		}
	}
	if err := r.alerts.ProjectPass(t.Context(), map[string]time.Time{"old-b": left}, alertsAt("2026-12-22T16:00:00Z")); err != nil {
		t.Fatal(err)
	}
	if a, b := alertsTask(r, cards["project/old-a"]), alertsTask(r, cards["project/old-b"]); a.Status != "closed" || kernel.Final(b.Status) {
		t.Fatalf("old-a's card %s, old-b's %s; want the removed project's closed and the other open", a.Status, b.Status)
	}
	unmade := chain.RunnerHold{Key: "unmade", Words: "factoryd cannot make the pods", At: live, Lines: []string{"job 7"}}
	if err := r.alerts.RunnerPass(t.Context(), []chain.RunnerHold{unmade}, false, live); err != nil {
		t.Fatal(err)
	}
	if counted, err := factoryd.PlatformAlertsSince(t.Context(), r.pg, []string{factoryNamespace}, live.Add(-time.Minute), live.Add(time.Hour)); err != nil || len(counted) != 1 || counted[0].Fingerprint != "ci/unmade" {
		t.Fatalf("the roll's watch counts %+v, %v; want the pods that factoryd cannot make", counted, err)
	}
}

// adminKV answers the Forgejo site admin's login.
type adminKV map[string]string

func (kv adminKV) KV(context.Context, string) (map[string]string, error) { return kv, nil }

// The alert on a store account fires. A new factoryd on the same rows cannot
// delete the account either: the row stays firing, also when the runner pods'
// pass ends every alert of its own. Once the delete passes, the row ends and its
// card closes, though no runner pod runs and a job waits.
func TestOnlyACleanSweepEndsTheAlertOnAStoreAccount(t *testing.T) {
	const account = "run-1767225600-0123abcd"
	r := newAlertRig(t)
	ctx := t.Context()
	r.fj.AddUser(account, "pw")
	r.fj.Fail("DELETE /api/v1/admin/users/{user}", 500, `{"message":"down"}`)
	start := time.Now()
	hold := chain.RunnerHold{Key: "left", Alert: "factoryd cannot delete a store account", Action: "Read the value.", At: start, Lines: []string{account + ": 500"}}
	if err := r.alerts.AccountPass(ctx, []chain.RunnerHold{hold}, false, start); err != nil {
		t.Fatal(err)
	}
	rows := alertsRows(r)
	if len(rows) != 1 || rows[0].Source != "factoryd cannot delete a store account" || alertsTask(r, rows[0].TaskID).Kind != "human" {
		t.Fatalf("rows %+v, want one with a human card", rows)
	}
	firing := func() bool {
		_, ok := factoryd.FiringSince(alertsRows(r)[0])
		return ok
	}
	next := &chain.RunAccounts{Forgejo: r.f, OpenBao: adminKV{"username": r.fj.AdminUser, "password": r.fj.AdminPassword}, Kube: r.kube, Raise: r.alerts.AccountPass}
	next.Sweep(ctx)
	if err := r.alerts.RunnerPass(ctx, nil, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !firing() || r.fj.User(account) == nil {
		t.Fatalf("after the restart: firing %v, account %v; want both", firing(), r.fj.User(account))
	}
	r.fj.Unhandle("DELETE /api/v1/admin/users/{user}")
	waits := chain.RunnerHold{Key: "no-room", Words: "no node has room for them", At: start, Lines: []string{"job 7 gets no runner pod"}}
	if err := r.alerts.RunnerPass(ctx, []chain.RunnerHold{waits}, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	next.SweepSoon()
	next.Sweep(ctx)
	if card := alertsTask(r, rows[0].TaskID); firing() || r.fj.User(account) != nil || card.Status != "closed" {
		t.Errorf("after the delete: firing %v, account %v, card %s; want the row ended and the card closed", firing(), r.fj.User(account), card.Status)
	}
}
