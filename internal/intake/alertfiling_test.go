package intake_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/signoztest"
)

const (
	alertsFiredAt    = "2026-09-28T20:01:29Z"
	alertsNeverEnds  = "0001-01-01T00:00:00Z"
	alertsResolvedAt = "2026-09-28T20:40:29Z"
	// alertsInfraRepo is the repository of the project infra, which runs
	// no agents, on the namespaces platform and forgejo.
	alertsInfraRepo = "sf/ai-software-factory-infra"
)

// alertsAt is the time of an RFC 3339 stamp.
func alertsAt(stamp string) time.Time {
	at, err := time.Parse(time.RFC3339, stamp)
	if err != nil {
		panic(err)
	}
	return at
}

// alertsPost delivers SigNoz's webhook of alerts with the basic auth of
// user and password ("" sends none).
func alertsPost(r *alertRig, user, password string, alerts ...map[string]any) *httptest.ResponseRecorder {
	r.t.Helper()
	body, err := json.Marshal(map[string]any{"alerts": alerts})
	if err != nil {
		r.t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/webhooks/signoz", bytes.NewReader(body))
	if user != "" || password != "" {
		req.SetBasicAuth(user, password)
	}
	rec := httptest.NewRecorder()
	r.alerts.ServeHTTP(rec, req)
	return rec
}

// alertsDeliver posts alerts and fails the test unless the answer is 200.
func alertsDeliver(r *alertRig, alerts ...map[string]any) {
	r.t.Helper()
	if rec := r.postAlerts(alerts...); rec.Code != http.StatusOK {
		r.t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
}

// alertsIssues are the issues of repo as "title\n\nbody", by number.
func alertsIssues(r *alertRig, repo string) []string {
	rp := r.fj.Repo(repo)
	if rp == nil {
		return nil
	}
	var out []string
	r.fj.Edit(func() {
		for _, is := range rp.Issues {
			if is.Pull == nil {
				out = append(out, is.Title+"\n\n"+is.Body)
			}
		}
	})
	return out
}

// alertsLabels are the labels of issue n of repo.
func alertsLabels(r *alertRig, repo string, n int64) []string {
	var out []string
	rp := r.fj.Repo(repo)
	r.fj.Edit(func() { out = slices.Clone(rp.Issues[n-1].Labels) })
	return out
}

// alertsComments are the comments of every issue of the rig's
// repositories as "#<issue> <body>", in the order they were posted.
func alertsComments(r *alertRig) []string {
	type posted struct {
		id   int64
		text string
	}
	var all []posted
	for _, repo := range []string{codeRepo, demoRepo, alertsInfraRepo} {
		rp := r.fj.Repo(repo)
		if rp == nil {
			continue
		}
		r.fj.Edit(func() {
			for _, is := range rp.Issues {
				for _, c := range is.Comments {
					all = append(all, posted{c.ID, fmt.Sprintf("#%d %s", is.Number, c.Body)})
				}
			}
		})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].id < all[j].id })
	out := []string{}
	for _, p := range all {
		out = append(out, p.text)
	}
	return out
}

// alertsRows are the alerts rows, oldest first.
func alertsRows(r *alertRig) []factoryd.Alert {
	r.t.Helper()
	rows, err := r.pg.Alerts(context.Background(), 1000)
	if err != nil {
		r.t.Fatal(err)
	}
	slices.Reverse(rows)
	return rows
}

// alertsTasks are the cards, oldest first.
func alertsTasks(r *alertRig) []kernel.Task {
	r.t.Helper()
	ctx := context.Background()
	rows, err := r.pg.DB().QueryContext(ctx, `SELECT id FROM tasks ORDER BY created_at, id`)
	if err != nil {
		r.t.Fatal(err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			r.t.Fatal(err)
		}
		ids = append(ids, id)
	}
	rows.Close()
	var out []kernel.Task
	for _, id := range ids {
		out = append(out, alertsTask(r, id))
	}
	return out
}

// alertsTask is card id; a missing card is the zero task.
func alertsTask(r *alertRig, id string) kernel.Task {
	r.t.Helper()
	t, _, err := r.pg.Task(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return t
}

// alertsEnd makes card id final in status, finished at at.
func alertsEnd(r *alertRig, id, status string, at time.Time) {
	r.t.Helper()
	if _, err := r.pg.DB().ExecContext(context.Background(), `UPDATE tasks SET status = $2, finished_at = $3 WHERE id = $1`, id, status, at); err != nil {
		r.t.Fatal(err)
	}
}

// alertsFailCards makes the next n inserts of a card fail in the database,
// as a store that is down, and answers the heal that lets the later ones
// through at once.
func alertsFailCards(r *alertRig, n int) (heal func()) {
	r.t.Helper()
	db := r.pg.DB()
	ctx := context.Background()
	for _, q := range []string{
		`DROP TRIGGER IF EXISTS alerts_fail_cards ON tasks`,
		`DROP SEQUENCE IF EXISTS alerts_fail_cards`,
		`CREATE SEQUENCE alerts_fail_cards`,
		fmt.Sprintf(`CREATE OR REPLACE FUNCTION alerts_fail_cards() RETURNS trigger AS $$
		BEGIN
			IF nextval('alerts_fail_cards') <= %d THEN RAISE EXCEPTION 'database down'; END IF;
			RETURN NEW;
		END $$ LANGUAGE plpgsql`, n),
		`CREATE TRIGGER alerts_fail_cards BEFORE INSERT ON tasks FOR EACH ROW EXECUTE FUNCTION alerts_fail_cards()`,
	} {
		if _, err := db.ExecContext(ctx, q); err != nil {
			r.t.Fatal(err)
		}
	}
	heal = func() {
		for _, q := range []string{`DROP TRIGGER IF EXISTS alerts_fail_cards ON tasks`, `DROP FUNCTION IF EXISTS alerts_fail_cards()`,
			`DROP SEQUENCE IF EXISTS alerts_fail_cards`} {
			if _, err := db.ExecContext(ctx, q); err != nil {
				r.t.Fatal(err)
			}
		}
	}
	r.t.Cleanup(heal)
	return heal
}

// alertsFiring is a firing of rule name in namespace as SigNoz's webhook
// delivers it, its project label the namespace's, labels added, and the
// same alert as SigNoz's list holds it.
func alertsFiring(fingerprint, name, namespace, project, startsAt string, labels ...string) (map[string]any, signoztest.Alert) {
	a := sigAlert("firing", fingerprint, namespace, startsAt, alertsNeverEnds)
	l := a["labels"].(map[string]string)
	l["alertname"], l["project"] = name, project
	for i := 0; i < len(labels); i += 2 {
		l[labels[i]] = labels[i+1]
	}
	return a, signoztest.Alert{Labels: maps.Clone(l), Annotations: maps.Clone(a["annotations"].(map[string]string)), StartsAt: alertsAt(startsAt),
		GeneratorURL: a["generatorURL"].(string), Fingerprint: fingerprint}
}

// alertsSweep runs SweepSigNoz at the stamp now.
func alertsSweep(r *alertRig, now string) {
	r.t.Helper()
	if err := r.alerts.SweepSigNoz(context.Background(), alertsAt(now)); err != nil {
		r.t.Fatal(err)
	}
}

func TestTheAlertWebhookTakesOnlyItsBasicAuth(t *testing.T) {
	r := newAlertRig(t, "alerts")
	for _, c := range []struct {
		name, user, password string
		configured           string
		want                 int
	}{
		{"no credentials", "", "", hookPassword, http.StatusUnauthorized},
		{"wrong password", hookUser, "nope", hookPassword, http.StatusUnauthorized},
		{"wrong user", "other", hookPassword, hookPassword, http.StatusUnauthorized},
		{"no password configured", hookUser, "", "", http.StatusUnauthorized},
		{"right", hookUser, hookPassword, hookPassword, http.StatusOK},
	} {
		r.alerts.Password = c.configured
		rec := alertsPost(r, c.user, c.password, sigAlert("firing", "fp1", "demo-staging", alertsFiredAt, alertsNeverEnds))
		if rec.Code != c.want {
			t.Fatalf("%s: status %d, want %d", c.name, rec.Code, c.want)
		}
		if c.want == http.StatusUnauthorized {
			if rec.Header().Get("WWW-Authenticate") == "" || len(alertsIssues(r, demoRepo)) != 0 || len(alertsRows(r)) != 0 {
				t.Fatalf("%s: refused, but WWW-Authenticate %q, %d issues, %d alert rows", c.name, rec.Header().Get("WWW-Authenticate"),
					len(alertsIssues(r, demoRepo)), len(alertsRows(r)))
			}
		}
	}
	if len(alertsIssues(r, demoRepo)) != 1 {
		t.Fatalf("the right credentials filed %d issues, want 1", len(alertsIssues(r, demoRepo)))
	}
}

func TestAFiringFilesABugIssueThatStartsAnAgentCard(t *testing.T) {
	r := newAlertRig(t, "alerts")
	alertsDeliver(r, sigAlert("firing", "fp1", "demo-staging", alertsFiredAt, alertsNeverEnds))
	issues := alertsIssues(r, demoRepo)
	head := "Why: The alert 5xx rate above 5 % fires on demo-staging and may point at a fault there.\n\nSummary: The agent reads the alert, finds the cause and fixes it, or shows that the alert is noise. The alert resolves once the fault is gone.\n\n---\n\n"
	want := "Look into the alert 5xx rate above 5 % on demo-staging\n\n" + head +
		"SigNoz fires the alert 5xx rate above 5 % in namespace demo-staging of project demo-app.\n\n" +
		"Firing since 2026-09-28T20:01:29Z. SigNoz: hxxps://signoz[.]example/alerts/overview?ruleId=r-1\n\n" +
		"Value and annotations:\n\n```\nvalue=14.29\nsummary=5xx share of the requests over 5 minutes\n```\n\n" +
		"Labels:\n\n```\nalertname=5xx rate above 5 %\nnamespace=demo-staging\nproject=demo-app\nruleId=r-1\nseverity=critical\nthreshold.name=critical\n```\n\n" +
		"Filed by the factory from the SigNoz alert fp1."
	if len(issues) != 1 || issues[0] != want {
		t.Fatalf("issues %q, want one:\n%s", issues, want)
	}
	if got := alertsLabels(r, demoRepo, 1); !slices.Equal(got, []string{"bug", "state/queued"}) {
		t.Fatalf("labels %v, want [bug state/queued]", got)
	}
	tasks := alertsTasks(r)
	if len(tasks) != 1 {
		t.Fatalf("tasks %d, want 1", len(tasks))
	}
	task := tasks[0]
	if task.Repository != demoRepo || task.IssueNumber != 1 || task.Kind != "agent" || task.Status != "queued" ||
		task.SHA != r.fj.Branch(demoRepo, "main") || task.Source != kernel.SourceAlert || task.ReproCommand != "" || task.BudgetEUR != 1.5 ||
		task.Author != r.fj.BotUser || task.AuthorWriter || factoryd.AuthorStanding(task) != harness.StandingTelemetry || task.Objective != strings.Replace(want, head, "", 1) {
		t.Fatalf("task %+v", task)
	}
	// the card keeps the alert's start beside its firing line, which a
	// screen shows in the reader's zone
	if want := (kernel.Moments{{At: time.Date(2026, 9, 28, 20, 1, 29, 0, time.UTC), Layout: kernel.LayoutRFC3339}}); !reflect.DeepEqual(task.Moments, want) {
		t.Fatalf("the card's moments %+v, want %+v", task.Moments, want)
	}
	if got := r.wf.Started(); !slices.Equal(got, []string{task.ID}) {
		t.Fatalf("started %v, want [%s]", got, task.ID)
	}
	rows := alertsRows(r)
	if len(rows) != 1 {
		t.Fatalf("alert rows %d, want 1", len(rows))
	}
	a := rows[0]
	if a.Kind != factoryd.AlertSigNoz || a.Source != "5xx rate above 5 %" || a.TaskID != task.ID || a.Fingerprint != "fp1" || a.Verdict != "" ||
		a.Detail["project"] != "demo-app" || a.Detail["namespace"] != "demo-staging" || a.Detail["issue"] != float64(1) ||
		a.Detail["starts_at"] != alertsFiredAt || a.Detail["link"] != "https://signoz.example/alerts/overview?ruleId=r-1" {
		t.Fatalf("alert row %+v", a)
	}
}

// One issue per fingerprint: a resent notification files nothing, a new firing
// while its card is open is a comment, and a firing after the card ended is a
// new issue.
func TestOneFingerprintFilesOneIssueAndAFiringAgainIsAComment(t *testing.T) {
	r := newAlertRig(t, "alerts")
	alertsDeliver(r, sigAlert("firing", "fp1", "demo-staging", alertsFiredAt, alertsNeverEnds))
	alertsDeliver(r, sigAlert("firing", "fp1", "demo-staging", alertsFiredAt, alertsNeverEnds),
		sigAlert("firing", "fp2", "demo-prod", alertsFiredAt, alertsNeverEnds))
	issues := alertsIssues(r, demoRepo)
	if len(issues) != 2 || len(alertsComments(r)) != 0 || len(alertsTasks(r)) != 2 {
		t.Fatalf("after a resend and a second fingerprint: %d issues, %d comments, %d tasks; want 2, 0, 2", len(issues), len(alertsComments(r)), len(alertsTasks(r)))
	}
	if !strings.HasPrefix(issues[1], "Look into the alert 5xx rate above 5 % on demo-prod\n") {
		t.Fatalf("second issue %q", issues[1])
	}
	alertsDeliver(r, sigAlert("firing", "fp1", "demo-staging", "2026-09-28T21:00:00Z", alertsNeverEnds))
	if got, want := alertsComments(r), []string{"#1 The alert fired again at 2026-09-28T21:00:00Z.\n\n```\nvalue=14.29\n```"}; !slices.Equal(got, want) {
		t.Fatalf("comments %q, want %q", got, want)
	}
	alertsDeliver(r, sigAlert("firing", "fp1", "demo-staging", "2026-09-28T21:00:00Z", alertsNeverEnds))
	if len(alertsComments(r)) != 1 || len(alertsIssues(r, demoRepo)) != 2 {
		t.Fatalf("the re-firing resent: %d comments, %d issues; want 1, 2", len(alertsComments(r)), len(alertsIssues(r, demoRepo)))
	}
	alertsEnd(r, alertsRows(r)[0].TaskID, "done", time.Now())
	alertsDeliver(r, sigAlert("firing", "fp1", "demo-staging", "2026-09-28T21:00:00Z", alertsNeverEnds))
	if n := len(alertsIssues(r, demoRepo)); n != 2 {
		t.Fatalf("the same firing resent after its card ended filed issue %d", n)
	}
	alertsDeliver(r, sigAlert("firing", "fp1", "demo-staging", "2026-09-28T22:00:00Z", alertsNeverEnds))
	if len(alertsIssues(r, demoRepo)) != 3 || len(alertsTasks(r)) != 3 || len(alertsRows(r)) != 3 || len(alertsComments(r)) != 1 {
		t.Fatalf("a new firing after the card ended: %d issues, %d tasks, %d rows, %d comments; want 3, 3, 3, 1",
			len(alertsIssues(r, demoRepo)), len(alertsTasks(r)), len(alertsRows(r)), len(alertsComments(r)))
	}
}
