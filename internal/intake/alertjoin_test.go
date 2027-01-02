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

// A card that ended takes no firing, for nobody would look at it there: the rule
// fires from 14:00 to 14:30 and its clear closes the card, and a firing at
// 14:40, ten minutes later, files a card of its own.
func TestAFiringAfterItsCardEndedFilesItsOwnCard(t *testing.T) {
	r := newAlertRig(t)
	alertsHumanDemo(r)
	alertsDeliver(r, sigAlert("firing", "fp-room", "demo-staging", "2026-12-22T14:00:00Z", alertsNeverEnds))
	alertsDeliver(r, sigAlert("resolved", "fp-room", "demo-staging", "2026-12-22T14:00:00Z", "2026-12-22T14:30:00Z"))
	card := alertsTasks(r)[0]
	if card.Status != "closed" {
		t.Fatalf("the card is %s after the clear, want closed", card.Status)
	}
	alertsDeliver(r, sigAlert("firing", "fp-room", "demo-staging", "2026-12-22T14:40:00Z", alertsNeverEnds))
	tasks := alertsTasks(r)
	if len(tasks) != 2 || kernel.Final(tasks[1].Status) && kernel.Final(tasks[0].Status) {
		t.Fatalf("cards %+v, want a second one that is open", tasks)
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

// An alert that clears ends its card at every rung, whatever raised it and
// whoever acted on it: a card that waits for the project agent, one that a human
// commented on, and one that stands at the human close with when their alert
// fired and when it cleared, and no ask stays open. factoryd's own runner alert
// fires at 14:00 and clears at the poll of 14:20 that sees a runner pod run.
func TestAnAlertThatClearsEndsItsCardAtEveryRung(t *testing.T) {
	r := newAlertRig(t)
	ctx := context.Background()
	alertsHumanDemo(r)
	alertsDeliver(r, sigAlert("firing", "fp-agent", "demo-staging", "2026-12-22T14:00:00Z", alertsNeverEnds),
		sigAlert("firing", "fp-human", "demo-prod", "2026-12-22T14:00:00Z", alertsNeverEnds))
	hold := chain.RunnerHold{Key: "no-room", Words: alerts.NoRoomWords, At: alertsAt("2026-12-22T14:00:00Z"), Lines: []string{"job 7 gets no runner pod"}}
	if err := r.alerts.RunnerPass(ctx, []chain.RunnerHold{hold}, false, alertsAt("2026-12-22T14:15:00Z")); err != nil {
		t.Fatal(err)
	}
	cards := map[string]kernel.Task{}
	for _, row := range alertsRows(r) {
		cards[row.Fingerprint] = alertsTask(r, row.TaskID)
	}
	if len(cards) != 3 {
		t.Fatalf("cards %+v, want one per alert", cards)
	}
	human := cards["fp-human"]
	if _, err := r.pg.InsertIntakeEvent(ctx, kernel.IntakeEvent{TaskID: human.ID, Kind: "comment", Author: writer, Body: "Looking."}); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pg.DB().ExecContext(ctx, `UPDATE cases SET status = 'at_human', owner_rung = 3, next_wake_at = NULL WHERE task_id = $1`, human.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.pg.TransitionTask(ctx, human.ID, []string{human.Status}, "waiting-human"); err != nil {
		t.Fatal(err)
	}
	alertsDeliver(r, sigAlert("resolved", "fp-agent", "demo-staging", "2026-12-22T14:00:00Z", "2026-12-22T14:04:00Z"),
		sigAlert("resolved", "fp-human", "demo-prod", "2026-12-22T14:00:00Z", "2026-12-22T14:04:00Z"))
	if err := r.alerts.RunnerPass(ctx, nil, true, alertsAt("2026-12-22T14:20:00Z")); err != nil {
		t.Fatal(err)
	}
	for fp, want := range map[string]string{
		"fp-agent":   "The alert fired from 2026-12-22T14:00:00Z until 2026-12-22T14:04:00Z.",
		"fp-human":   "The alert fired from 2026-12-22T14:00:00Z until 2026-12-22T14:04:00Z.",
		"ci/no-room": "The alert fired from 2026-12-22T14:00:00Z until 2026-12-22T14:20:00Z.",
	} {
		if got := alertsTask(r, cards[fp].ID); got.Status != "closed" || got.ClosingReason != want {
			t.Errorf("%s's card %s for %q, want closed for %q", fp, got.Status, got.ClosingReason, want)
		}
		if open, err := r.pg.OpenCasesOf(ctx, cards[fp].ID); err != nil || len(open) != 0 {
			t.Errorf("%s's card keeps the cases %+v, %v; want none", fp, open, err)
		}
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

// A cause of the CI spawner with an action of its own says that one on its
// card; a cause with none says the alert's.
func TestARunnerAlertSaysTheActionOfItsCause(t *testing.T) {
	r := newAlertRig(t)
	at := alertsAt("2026-12-22T14:00:00Z")
	holds := []chain.RunnerHold{
		{Key: "main-queue", Words: "main waits", Action: "give the nodes more room", At: at, Lines: []string{"job 7"}},
		{Key: "no-room", Words: alerts.NoRoomWords, At: at, Lines: []string{"job 8"}},
	}
	if err := r.alerts.RunnerPass(t.Context(), holds, false, at.Add(alerts.CardHold(alerts.RunnerRule+alerts.NoRoomWords))); err != nil {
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
