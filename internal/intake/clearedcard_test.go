package intake_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/signoztest"
)

const (
	// clearedFires and clearedCleared are fp1's ask while it fires and once
	// it cleared.
	clearedFires   = "SigNoz fires the alert “5xx rate above 5 %” on demo-staging"
	clearedCleared = "SigNoz cleared the alert “5xx rate above 5 %” on demo-staging"
	// clearedFiled ends the body of an alert's issue before the sections
	// factoryd read for it.
	clearedFiled = "Filed by the factory from the SigNoz alert fp1."
)

// clearedFail makes every write to table that check refuses fail until the
// test ends or clearedHeal drops it; rows already there stay.
func clearedFail(t *testing.T, r *alertRig, table, check string) {
	t.Helper()
	db := r.pg.DB()
	if _, err := db.ExecContext(context.Background(), `ALTER TABLE `+table+` DROP CONSTRAINT IF EXISTS cleared_fail`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(context.Background(), `ALTER TABLE `+table+` ADD CONSTRAINT cleared_fail CHECK (`+check+`) NOT VALID`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { clearedHeal(t, r, table) })
}

// clearedHeal drops table's failing check.
func clearedHeal(t *testing.T, r *alertRig, table string) {
	t.Helper()
	if _, err := r.pg.DB().ExecContext(context.Background(), `ALTER TABLE `+table+` DROP CONSTRAINT IF EXISTS cleared_fail`); err != nil {
		t.Fatal(err)
	}
}

// clearedAskRow is the detail of card id's newest question_asked row.
func clearedAskRow(t *testing.T, r *alertRig, id string) map[string]any {
	t.Helper()
	rows := clearedEvents(t, r, id, kernel.EventQuestionAsked)
	if len(rows) == 0 {
		t.Fatalf("card %s has no question_asked row", id)
	}
	return rows[0].Detail
}

// clearedLiveAsk is card id's live ask.
func clearedLiveAsk(t *testing.T, r *alertRig, id string) factoryd.Case {
	t.Helper()
	c, err := r.pg.NewestAskCase(context.Background(), id)
	if err != nil || c.ID == 0 {
		t.Fatalf("the card's live ask: %+v, %v", c, err)
	}
	return c
}

// clearedStory is the story of the face stored on card id's ask row, and
// the row.
func clearedStory(t *testing.T, r *alertRig, id string) (factoryd.Story, map[string]any) {
	t.Helper()
	row := clearedAskRow(t, r, id)
	b, err := json.Marshal(row["story"])
	if err != nil {
		t.Fatal(err)
	}
	var story factoryd.Story
	if err := json.Unmarshal(b, &story); err != nil {
		t.Fatal(err)
	}
	return story, row
}

// A human card names what fires where. Once the alert clears, a card a human
// keeps says it cleared and when it fired, and a firing after that says it
// fires again. The title and why line match the ask.
func TestAnAlertsHumanCardSaysWhatHappened(t *testing.T) {
	r := clearedHeld(t)
	id := clearedRow(t, r, "fp1").TaskID
	face := func() factoryd.AskFace {
		t.Helper()
		c := clearedLiveAsk(t, r, id)
		return factoryd.FaceOf(c, factoryd.Facts{CaseFacts: factoryd.FactsOf(c), Card: clearedTask(t, r, id)})
	}
	head := func(ask, why string) {
		t.Helper()
		card := clearedTask(t, r, id)
		if factoryd.CardTitle(card) != ask || card.Why != why || !strings.HasSuffix(card.Objective, "Filed by the factory.") {
			t.Fatalf("the card's title %q, why %q, text %q; want %q, %q and the text as filed", factoryd.CardTitle(card), card.Why, card.Objective, ask, why)
		}
		// the board reads the card's newest ask row, whose face is stored again
		row := clearedAskRow(t, r, id)
		if _, _, q := factoryd.BoardAsk(clearedLiveAsk(t, r, id), row); q == nil || q.Ask != ask || q.Why != why {
			t.Fatalf("the board's question %+v, want ask %q and why %q", q, ask, why)
		}
		// and Act reads its choices from that row
		var choices []string
		for _, o := range factoryd.AskOffers(row) {
			choices = append(choices, o.Value)
		}
		if want := []string{factoryd.AnswerNoted, factoryd.AnswerPark}; !slices.Equal(choices, want) {
			t.Fatalf("the ask row offers %v, want %v", choices, want)
		}
	}
	answers := func(f factoryd.AskFace) []string {
		var out []string
		for _, a := range f.Answers {
			out = append(out, a.Label)
		}
		return out
	}
	firing := face()
	if firing.Ask != clearedFires || firing.Why != "It may point at a fault on demo-staging, and the project runs no agents." ||
		!slices.Equal(answers(firing), []string{"Noted", "Not now"}) {
		t.Fatalf("the firing card asks %q, why %q, answers %v", firing.Ask, firing.Why, answers(firing))
	}
	head(firing.Ask, firing.Why)
	clearedPost(t, r, sigAlert("resolved", "fp1", "demo-staging", clearedFiredAt, clearedResolvedAt))
	cleared := face()
	if cleared.Ask != clearedCleared || cleared.Why != "The fault behind it may still be there, though the alert no longer fires." ||
		cleared.Story.Happened != "It fired from 28 September at 20:01 UTC until 28 September at 20:40 UTC." || !slices.Equal(answers(cleared), []string{"Noted", "Not now"}) {
		t.Fatalf("the cleared card asks %q, why %q, happened %q, answers %v", cleared.Ask, cleared.Why, cleared.Story.Happened, answers(cleared))
	}
	head(cleared.Ask, cleared.Why)
	clearedPost(t, r, sigAlert("firing", "fp1", "demo-staging", "2026-09-28T21:10:00Z", clearedNever))
	again := face()
	if again.Ask != firing.Ask || again.Why != firing.Why || again.Story.Happened != "It has fired since 28 September at 21:10 UTC, at 14.29." {
		t.Fatalf("the card fired again asks %q, why %q, happened %q", again.Ask, again.Why, again.Story.Happened)
	}
	head(firing.Ask, firing.Why)
}

// A resolve whose write fails at its last step leaves the card, its case and
// its row as they were. The next delivery writes all three together with one
// resolve comment.
func TestAnAlertsCardAndItsAskRowChangeTogether(t *testing.T) {
	r := clearedHeld(t)
	id := clearedRow(t, r, "fp1").TaskID
	clearedFace(t, r, id)
	issue := clearedTask(t, r, id).IssueNumber
	said := func() []string {
		t.Helper()
		caseAsk, _ := clearedLiveAsk(t, r, id).Facts["ask"].(string)
		rowAsk, _ := clearedAskRow(t, r, id)["ask"].(string)
		return []string{factoryd.CardTitle(clearedTask(t, r, id)), caseAsk, rowAsk}
	}
	clearedFail(t, r, "events", fmt.Sprintf("kind <> %s OR detail->>'ask' IS DISTINCT FROM %s", clearedQuote(kernel.EventQuestionAsked), clearedQuote(clearedCleared)))
	r.postAlerts(sigAlert("resolved", "fp1", "demo-staging", clearedFiredAt, clearedResolvedAt))
	if got := said(); !slices.Equal(got, []string{clearedFires, clearedFires, clearedFires}) || len(clearedComments(r, issue)) != 0 {
		t.Fatalf("after the failed write: title, case and row say %q, comments %q; want all three firing and no comment", got, clearedComments(r, issue))
	}
	clearedHeal(t, r, "events")
	clearedPost(t, r, sigAlert("resolved", "fp1", "demo-staging", clearedFiredAt, clearedResolvedAt))
	if got := said(); !slices.Equal(got, []string{clearedCleared, clearedCleared, clearedCleared}) || len(clearedComments(r, issue)) != 1 {
		t.Fatalf("after the next delivery: title, case and row say %q, comments %q; want all three cleared and the resolve's one comment", got, clearedComments(r, issue))
	}
}

// clearedQuote is s as an SQL string literal.
func clearedQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'" }

// A resolve of the alert of a human card that stays open writes resolved_at and
// a face that says when it fired and resolved. A new firing puts the card back
// to firing, and a failed card write leaves the row so the next delivery retries.
func TestAResolvedAlertsCardSaysItResolved(t *testing.T) {
	r := clearedHeld(t)
	id := clearedRow(t, r, "fp1").TaskID
	clearedFace(t, r, id)
	issue := clearedTask(t, r, id).IssueNumber
	if story, _ := clearedStory(t, r, id); !strings.HasPrefix(story.Happened, "It has fired since ") {
		t.Fatalf("the firing card's story = %q, want it firing", story.Happened)
	}
	clearedFail(t, r, "cases", "facts->>'resolved_at' IS DISTINCT FROM "+clearedQuote(clearedResolvedAt))
	r.postAlerts(sigAlert("resolved", "fp1", "demo-staging", clearedFiredAt, clearedResolvedAt))
	clearedHeal(t, r, "cases")
	clearedPost(t, r, sigAlert("resolved", "fp1", "demo-staging", clearedFiredAt, clearedResolvedAt))
	if want := []string{"Resolved at " + clearedResolvedAt}; !slices.Equal(clearedComments(r, issue), want) {
		t.Fatalf("comments %q, want the resolve's once", clearedComments(r, issue))
	}
	if got := clearedLiveAsk(t, r, id).Facts["resolved_at"]; got != clearedResolvedAt {
		t.Fatalf("the case's resolved_at = %v, want %s", got, clearedResolvedAt)
	}
	story, face := clearedStory(t, r, id)
	pick, _ := face["preselected"].(map[string]any)
	if story.Happened != "It fired from 28 September at 20:01 UTC until 28 September at 20:40 UTC." || pick["action"] != "choice:"+factoryd.AnswerNoted || face["recommended_by"] != "the factory" {
		t.Fatalf("the stored face = %+v, want the resolve's time and Noted as the factory's pick", face)
	}
	clearedFail(t, r, "cases", "facts->>'resolved_at' IS DISTINCT FROM ''")
	r.postAlerts(sigAlert("firing", "fp1", "demo-staging", "2026-09-28T21:00:00Z", clearedNever))
	clearedHeal(t, r, "cases")
	clearedPost(t, r, sigAlert("firing", "fp1", "demo-staging", "2026-09-28T21:00:00Z", clearedNever))
	if got := clearedComments(r, issue); len(got) != 2 || !strings.HasPrefix(got[1], "The alert fired again at 2026-09-28T21:00:00Z.") {
		t.Fatalf("comments %q, want the new firing's once after the resolve's", got)
	}
	story, face = clearedStory(t, r, id)
	if clearedLiveAsk(t, r, id).Facts["resolved_at"] != "" || story.Happened != "It has fired since 28 September at 21:00 UTC, at 14.29." || face["preselected"] != nil {
		t.Fatalf("after a new firing: resolved_at %v, face %+v; want the card firing again", clearedLiveAsk(t, r, id).Facts["resolved_at"], face)
	}
}

// A resolve whose comment fails has written the card and not the row. A
// new firing before the resolve is finished puts the card back to firing
// all the same.
func TestANewFiringCorrectsTheCardOfAHalfDoneResolve(t *testing.T) {
	r := clearedHeld(t)
	id := clearedRow(t, r, "fp1").TaskID
	clearedFace(t, r, id)
	r.fj.FailTimes(fmt.Sprintf("POST /api/v1/repos/%s/issues/%d/comments", demoRepo, clearedTask(t, r, id).IssueNumber), 1, http.StatusInternalServerError, `{"message":"boom"}`)
	r.postAlerts(sigAlert("resolved", "fp1", "demo-staging", clearedFiredAt, clearedResolvedAt))
	clearedPost(t, r, sigAlert("firing", "fp1", "demo-staging", "2026-09-28T21:00:00Z", clearedNever))
	story, _ := clearedStory(t, r, id)
	if got := clearedLiveAsk(t, r, id).Facts["resolved_at"]; got != "" || story.Happened != "It has fired since 28 September at 21:00 UTC, at 14.29." {
		t.Fatalf("after a half-done resolve and a new firing: resolved_at %v, story %q; want the card firing", got, story.Happened)
	}
}

// AlertOnCard drops the factory's own pick of the old facts, so the new
// facts write theirs again, and keeps a pick a rung wrote.
func TestAlertOnCardKeepsOnlyARungsPick(t *testing.T) {
	r := clearedHeld(t)
	id := clearedRow(t, r, "fp1").TaskID
	card, c := clearedTask(t, r, id), clearedLiveAsk(t, r, id)
	q := factoryd.AlertClearedQuestion("SigNoz", "5xx rate above 5 %", "demo-staging", time.Date(2026, 9, 28, 20, 1, 29, 0, time.UTC), time.Date(2026, 9, 28, 20, 40, 29, 0, time.UTC))
	facts := map[string]any{"resolved_at": clearedResolvedAt}
	for _, tc := range []struct {
		name    string
		asked   map[string]any
		pick    string
		creator string
	}{
		{"the factory's pick", map[string]any{"recommendation": "Not now", "recommended_by": "the factory", "preselected": map[string]any{"action": "choice:" + factoryd.AnswerPark}}, "choice:" + factoryd.AnswerNoted, "the factory"},
		{"a rung's pick", map[string]any{"recommendation": "Not now", "recommended_by": "rung 2", "preselected": map[string]any{"action": "choice:" + factoryd.AnswerPark}}, "choice:" + factoryd.AnswerPark, "rung 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, set, face := factoryd.AlertOnCard(card, c, q, facts, tc.asked)
			if factoryd.CardTitle(got) != clearedCleared || got.Why != q.Why || set["resolved_at"] != clearedResolvedAt || c.Facts["resolved_at"] != nil {
				t.Fatalf("card %q why %q, set %v, the case's own facts %v; want the cleared card, resolved_at set and the case untouched",
					factoryd.CardTitle(got), got.Why, set, c.Facts)
			}
			pick, _ := face["preselected"].(map[string]any)
			if face["ask"] != clearedCleared || pick["action"] != tc.pick || face["recommended_by"] != tc.creator {
				t.Fatalf("face %+v, want ask %q, pick %q by %q", face, clearedCleared, tc.pick, tc.creator)
			}
		})
	}
}

// clearedEventAlert is a firing of the event rule name in demo-staging at
// startsAt, on object.
func clearedEventAlert(name, fp, startsAt, object string) map[string]any {
	a := sigAlert("firing", fp, "demo-staging", startsAt, clearedNever)
	l := a["labels"].(map[string]string)
	l["alertname"], l["event"], l["k8s.object.name"] = name, "true", object
	return a
}

// A rule labelled event marks a failure that happened. Its resolve is recorded
// but posts no comment, and the card waits for a human and offers only the
// close. A later firing for the same Job files no second card.
func TestAnEventAlertKeepsItsCardPastTheResolve(t *testing.T) {
	ctx := context.Background()
	r := newAlertRig(t, "cleared")
	clearedNoAgents(r)
	fired := clearedEventAlert("Job failed", "fp-job", "2026-10-28T16:34:31Z", "forgejo-dump-29885910")
	resolved := maps.Clone(fired)
	resolved["status"], resolved["endsAt"] = "resolved", "2026-10-28T16:49:37Z"
	clearedPost(t, r, fired, resolved)
	from := len(r.fj.Requests())
	if err := r.alerts.CloseCleared(ctx); err != nil {
		t.Fatal(err)
	}
	row := clearedRow(t, r, "fp-job")
	task := clearedTask(t, r, row.TaskID)
	if row.Detail["starts_at"] != "2026-10-28T16:34:31Z" || row.Detail["resolved_at"] != "2026-10-28T16:49:37Z" || row.Verdict != "" ||
		task.Status != "waiting-agent" || clearedIssueCalls(r, 0) != 0 {
		t.Fatalf("after the resolve and the pass: row %+v, task %s, %d calls to the issues; want the resolve recorded, no forge call, the card held",
			row, task.Status, clearedIssueCalls(r, 0))
	}
	cards := func() int {
		t.Helper()
		var n int
		if err := r.pg.DB().QueryRowContext(ctx, `SELECT count(*) FROM tasks`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	clearedPost(t, r, clearedEventAlert("Job failed", "fp-job", "2026-10-28T17:10:00Z", "forgejo-dump-29885910"))
	if cards() != 1 || clearedIssueCalls(r, from) != 0 {
		t.Fatalf("the same Job again on the held card: %d tasks, %d calls to the issues; want the one card and no forge call", cards(), clearedIssueCalls(r, from))
	}

	clearedFace(t, r, task.ID)
	ask := "SigNoz fires the alert “Job failed” on demo-staging"
	info := "Info: The Job `forgejo-dump-29885910` in namespace `demo-staging` failed: read its pods' logs " +
		"(`kubectl -n demo-staging logs job/forgejo-dump-29885910 --all-containers`). " +
		"The alert is an event, not a state: SigNoz's resolve only means the rule's window moved on, so this card closes when the CronJob `forgejo-dump` completes a run, or when a human closes it.\n\n" +
		"SigNoz fires the alert Job failed in namespace demo-staging of project demo-app."
	is := r.fj.Issue(demoRepo, 1)
	if is == nil || r.fj.Issue(demoRepo, 2) != nil || is.Title != ask || !strings.Contains(is.Body, info) ||
		!strings.Contains(is.Body, "\n\nChoices:\n- Noted\n- Not now\n\nThe factory asks") {
		t.Fatalf("issue %+v, want the one issue titled %q, with %q and its choices Noted and Not now", is, ask, info)
	}
	clearedPost(t, r, clearedEventAlert("Job failed", "fp-job", "2026-10-28T17:40:00Z", "forgejo-dump-29885910"))
	want := []string{"The alert fired again at 2026-10-28T17:40:00Z.\n\n```\nvalue=14.29\n```"}
	if r.fj.Issue(demoRepo, 2) != nil || cards() != 1 || !slices.Equal(clearedComments(r, 1), want) {
		t.Fatalf("the same Job again on the faced card: %d tasks, comments %q; want the one card and %q", cards(), clearedComments(r, 1), want)
	}
}

// clearedService is fp1 firing with the service label api.
func clearedService() map[string]any {
	a := sigAlert("firing", "fp1", "demo-staging", clearedFiredAt, clearedNever)
	a["labels"].(map[string]string)["service"] = "api"
	return a
}

// clearedTail is what follows the filed line in the body of demo-app's
// issue 1.
func clearedTail(t *testing.T, r *alertRig) string {
	t.Helper()
	is := r.fj.Issue(demoRepo, 1)
	if is == nil {
		t.Fatal("no issue filed")
	}
	_, after, ok := strings.Cut(is.Body, clearedFiled)
	if !ok {
		t.Fatalf("the body %q holds no %q", is.Body, clearedFiled)
	}
	return after
}

// The card of an alert with a service lists the service's error spans from
// ErrorSpanLead before the alert fired to its filing, or the one line that
// says the read failed or found none.
func TestAlertCardListsTheServicesErrorSpans(t *testing.T) {
	for _, c := range []struct {
		name  string
		spans []signoztest.Spans
		fail  bool
		want  string
	}{
		{"spans", []signoztest.Spans{{Name: "POST /v1/chat/completions", Status: "upstream answered 502", Count: 41}, {Name: "GET /healthz", Count: 2}}, false,
			"\n\nThe error spans of service `api` from 2026-09-28 19:46 UTC until the factory filed this card, as SigNoz counted them by operation and status:\n\n```\n" +
				"41 POST /v1/chat/completions: upstream answered 502\n2 GET /healthz\n```"},
		{"none", nil, false, "\n\nSigNoz holds no error span of service `api` from 2026-09-28 19:46 UTC until the factory filed this card."},
		{"failed", nil, true, "\n\nThe factory could not read the error spans of service `api`: POST /api/v5/query_range: status 500"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newAlertRig(t, "cleared")
			r.alerts.Health = nil
			r.signoz.SetSpans("api", c.spans...)
			if c.fail {
				// the login's two requests pass, the query fails
				r.signoz.Fail(nil, nil, signoztest.Status(http.StatusInternalServerError, `{"status":"error"}`))
			}
			clearedPost(t, r, clearedService())
			if got := clearedTail(t, r); got != c.want {
				t.Fatalf("after %q: %q, want %q", clearedFiled, got, c.want)
			}
			var queries []int64
			for _, q := range r.signoz.Requests() {
				if q.Path == "/api/v5/query_range" {
					var body struct{ Start int64 }
					if err := json.Unmarshal(q.Body, &body); err != nil {
						t.Fatal(err)
					}
					queries = append(queries, body.Start)
				}
			}
			if from := time.Date(2026, 9, 28, 19, 46, 29, 0, time.UTC).UnixMilli(); len(queries) != 1 || queries[0] != from {
				t.Fatalf("query starts %v, want one read from 2026-09-28T19:46:29Z (%d)", queries, from)
			}
		})
	}
}

// The card of an alert with a service carries the service's Deployment as
// factoryd read it, or the one line that says it could not; a rig without a
// health reader files the body as before.
func TestAlertCardCarriesTheDeploymentsHealth(t *testing.T) {
	for _, c := range []struct {
		name   string
		reader bool
		fail   bool
		want   string
	}{
		{"read", true, false, "\n\nThe Deployment `api` in `demo-staging` as the factory read it when it filed this card:\n\n```\n" +
			"Deployment api in namespace demo-staging: 1 of 1 ready (1 updated, 1 available)\nReplicaSets: none\nPods: none\nEvents of the last hour: none\n```"},
		{"failed", true, true,
			"\n\nThe factory could not read the Deployment `api` in `demo-staging`: the cluster did not answer the read of Deployment api in namespace demo-staging: try again shortly"},
		{"nil reader", false, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			var before int
			if c.fail {
				before = clearedReadsBefore(t) // on the database the rig below empties again
			}
			r := newAlertRig(t, "cleared")
			r.alerts.Spans = nil
			if !c.reader {
				r.alerts.Health = nil
			}
			r.api.Put(clearedDeployment, `{"spec":{"replicas":1,"selector":{"matchLabels":{"app":"api"}}},"status":{"readyReplicas":1,"updatedReplicas":1,"availableReplicas":1}}`)
			if c.fail {
				// the requests before the Deployment's read pass, the read fails
				faults := make([]kubetest.Fault, before)
				r.api.Fail(append(faults, kubetest.Status(http.StatusInternalServerError, `{"message":"boom"}`))...)
			}
			clearedPost(t, r, clearedService())
			if got := clearedTail(t, r); got != c.want {
				t.Fatalf("after %q: %q, want %q", clearedFiled, got, c.want)
			}
		})
	}
}

// clearedDeployment is the path of the Deployment api in demo-staging.
const clearedDeployment = "/apis/apps/v1/namespaces/demo-staging/deployments/api"

// clearedReadsBefore is how many requests the filing of clearedService
// sends to the Kubernetes API before it reads the Deployment api, measured
// on a rig of its own.
func clearedReadsBefore(t *testing.T) int {
	t.Helper()
	r := newAlertRig(t, "cleared")
	r.alerts.Spans = nil
	r.api.Put(clearedDeployment, `{"spec":{"replicas":1}}`)
	from := len(r.api.Requests())
	clearedPost(t, r, clearedService())
	reqs := r.api.Requests()[from:]
	i := slices.IndexFunc(reqs, func(q kubetest.Request) bool { return q.Method == http.MethodGet && q.Path == clearedDeployment })
	if i < 0 {
		t.Fatalf("the filing never read %s: %+v", clearedDeployment, reqs)
	}
	return i
}
