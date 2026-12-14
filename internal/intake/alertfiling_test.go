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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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

// alertsAllIssues counts the issues of every repository the rig holds.
func alertsAllIssues(r *alertRig) int {
	return len(alertsIssues(r, codeRepo)) + len(alertsIssues(r, demoRepo)) + len(alertsIssues(r, alertsInfraRepo))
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

// alertsRow is the newest alerts row of fingerprint.
func alertsRow(r *alertRig, fingerprint string) factoryd.Alert {
	r.t.Helper()
	row, _, err := r.pg.AlertByFingerprint(context.Background(), factoryd.AlertSigNoz, fingerprint)
	if err != nil {
		r.t.Fatal(err)
	}
	return row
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

// alertsHeldLabels are the labels a held human card keeps for its issue.
func alertsHeldLabels(r *alertRig, id string) []string {
	r.t.Helper()
	events, err := r.pg.TaskEventsOfKind(context.Background(), id, factoryd.EventQuestionAsked, 10)
	if err != nil {
		r.t.Fatal(err)
	}
	for _, e := range events {
		if e.Detail["held"] == true {
			var out []string
			for _, l := range e.Detail["labels"].([]any) {
				out = append(out, l.(string))
			}
			return out
		}
	}
	return nil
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

// alertsSetProject changes the configuration of project name in force.
func alertsSetProject(r *alertRig, name string, change func(*policy.ProjectConfig)) {
	r.t.Helper()
	projects := maps.Clone(r.tree.Projects)
	p := projects[name]
	change(&p)
	projects[name] = p
	r.setPolicy(treeOf(directTracks, projects))
}

// alertsSeedProjects adds the project infra, without agents, on the
// namespaces platform and forgejo, and factoryd's Deployments in factory,
// their last roll live at 10:31 on 2026-10-15.
func alertsSeedProjects(r *alertRig) {
	r.t.Helper()
	r.fj.AddRepo(alertsInfraRepo, map[string]string{"README.md": "infra\n"})
	r.fj.Grant(alertsInfraRepo, r.fj.BotUser, "write")
	r.fj.Grant(alertsInfraRepo, registrarUser, "admin")
	if _, err := r.f.EnsureLabels(context.Background(), "sf", "ai-software-factory-infra", factoryd.ProjectIssueLabels(directTracks)); err != nil {
		r.t.Fatal(err)
	}
	infra := seedProject(alertsInfraRepo)
	infra.Agents, infra.Namespaces = policy.AgentsNone, []string{"platform", "forgejo"}
	projects := maps.Clone(r.tree.Projects)
	projects["infra"] = infra
	r.setPolicy(treeOf(directTracks, projects))
	namespace(r.api, "platform", "infra")
	namespace(r.api, "forgejo", "infra")
	alertsDeployment(r, "factoryd", "2026-10-15T10:29:40Z", "2026-10-15T10:31:02Z")
	alertsDeployment(r, "factory-gateway", "2026-10-15T10:29:40Z", "2026-10-15T10:30:51Z")
}

// alertsDeployment stores Deployment name in the factory's namespace,
// applied by Flux at applied and its rollout complete at ready ("" for one
// still progressing).
func alertsDeployment(r *alertRig, name, applied, ready string) {
	progressing := map[string]string{"type": "Progressing", "status": "True", "reason": "ReplicaSetUpdated", "lastUpdateTime": applied}
	if ready != "" {
		progressing["reason"], progressing["lastUpdateTime"] = "NewReplicaSetAvailable", ready
	}
	b, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"managedFields": []map[string]string{
			{"manager": "kustomize-controller", "operation": "Apply", "time": applied},
			{"manager": "kube-controller-manager", "operation": "Update", "time": applied, "subresource": "status"}}},
		"spec":   map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []map[string]any{{"name": "c", "image": "git.example/sf/" + name + "@sha256:" + strings.Repeat("1", 64)}}}}},
		"status": map[string]any{"conditions": []map[string]string{progressing}},
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.api.Put("/apis/apps/v1/namespaces/"+factoryNamespace+"/deployments/"+name, string(b))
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
		task.SHA != r.fj.Branch(demoRepo, "main") || task.Source != factoryd.SourceAlert || task.ReproCommand != "" || task.BudgetEUR != 1.5 ||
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

// A delivery that fails after the issue was filed leaves its alerts row and is
// answered 200, so a redelivery files the same one card and not a second
// issue and card.
func TestARedeliveryAfterAFailedFilingFilesOneCard(t *testing.T) {
	r := newAlertRig(t, "alerts")
	heal := alertsFailCards(r, 1)
	if rec := r.postAlerts(sigAlert("firing", "fp1", "demo-staging", alertsFiredAt, alertsNeverEnds)); rec.Code != http.StatusOK {
		t.Fatalf("first post: status %d, want 200: %s", rec.Code, rec.Body)
	}
	rows := alertsRows(r)
	if len(rows) != 1 || rows[0].TaskID == "" {
		t.Fatalf("after the failed delivery: %d alert rows %+v; want 1 row with its card's id", len(rows), rows)
	}
	if n := len(alertsTasks(r)); n != 0 {
		t.Fatalf("after the failed delivery: %d tasks, want 0", n)
	}
	for i := 1; i <= 2; i++ {
		if rec := r.postAlerts(sigAlert("firing", "fp1", "demo-staging", alertsFiredAt, alertsNeverEnds)); rec.Code != http.StatusOK {
			t.Fatalf("retry %d: status %d, want 200", i, rec.Code)
		}
	}
	heal()
	rows = alertsRows(r)
	if len(rows) != 1 {
		t.Fatalf("after the retries: %d alert rows, want 1", len(rows))
	}
	id := rows[0].TaskID
	if n := len(alertsTasks(r)); n != 1 {
		t.Fatalf("after the retries: %d tasks, want 1", n)
	}
	if got := alertsTask(r, id).IssueNumber; got != 2 {
		t.Fatalf("card's issue %d, want 2 (issue #1 is the orphan of the failed delivery)", got)
	}
	if got := r.wf.Started(); !slices.Equal(got, []string{id}) {
		t.Fatalf("started %v, want [%s]", got, id)
	}
	if got := rows[0].Detail["issue"]; got != float64(2) {
		t.Fatalf("row's issue %v, want 2", got)
	}
	alertsDeliver(r, sigAlert("resolved", "fp1", "demo-staging", alertsFiredAt, alertsResolvedAt))
	if got, want := alertsComments(r), []string{"#2 Resolved at " + alertsResolvedAt}; !slices.Equal(got, want) {
		t.Fatalf("comments %q, want %q", got, want)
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

// A mention in the telemetry's value reaches the "fired again" comment
// neutralised: the intake sanitises with Outbound, not Inbound.
func TestAFiredAgainCommentCarriesTheValueNeutralised(t *testing.T) {
	r := newAlertRig(t, "alerts")
	alertsDeliver(r, sigAlert("firing", "fp1", "demo-staging", alertsFiredAt, alertsNeverEnds))
	again := sigAlert("firing", "fp1", "demo-staging", "2026-09-28T21:00:00Z", alertsNeverEnds)
	again["annotations"] = map[string]string{"value": "@root"}
	alertsDeliver(r, again)
	if got, want := alertsComments(r), []string{"#1 The alert fired again at 2026-09-28T21:00:00Z.\n\n```\nvalue=＠root\n```"}; !slices.Equal(got, want) {
		t.Fatalf("comments %q, want %q", got, want)
	}
}

func TestAResolveCommentsOnceEvenAfterItsCardEnded(t *testing.T) {
	r := newAlertRig(t, "alerts")
	alertsDeliver(r, sigAlert("firing", "fp1", "demo-staging", alertsFiredAt, alertsNeverEnds))
	alertsEnd(r, alertsRows(r)[0].TaskID, "done", time.Now())
	alertsDeliver(r, sigAlert("resolved", "fp1", "demo-staging", alertsFiredAt, alertsResolvedAt))
	alertsDeliver(r, sigAlert("resolved", "fp1", "demo-staging", alertsFiredAt, alertsResolvedAt))
	if got, want := alertsComments(r), []string{"#1 Resolved at 2026-09-28T20:40:29Z"}; !slices.Equal(got, want) {
		t.Fatalf("comments %q, want %q (once, on the issue although its card ended)", got, want)
	}
	if got := alertsRows(r)[0].Detail["resolved_at"]; got != alertsResolvedAt {
		t.Fatalf("resolved_at %v", got)
	}
	alertsDeliver(r, sigAlert("resolved", "fp-unknown", "demo-staging", alertsFiredAt, alertsResolvedAt))
	if len(alertsComments(r)) != 1 || len(alertsIssues(r, demoRepo)) != 1 {
		t.Fatalf("a resolve without a row: %d comments, %d issues", len(alertsComments(r)), len(alertsIssues(r, demoRepo)))
	}
}

// alertsNamespaceReads counts the reads of namespace's labels.
func alertsNamespaceReads(r *alertRig) map[string]int {
	reads := map[string]int{}
	for _, q := range r.api.Requests() {
		if ns, ok := strings.CutPrefix(q.Path, "/api/v1/namespaces/"); ok && q.Method == http.MethodGet && !strings.Contains(ns, "/") {
			reads[ns]++
		}
	}
	return reads
}

// The namespace label maps to the project through the namespace's
// factory/project label, read once. An alert without a project that owns
// its namespace is dropped with a 200 and nothing filed.
func TestAnAlertFilesOnTheProjectItsNamespaceIsLabelledWith(t *testing.T) {
	r := newAlertRig(t, "alerts")
	namespace(r.api, "stray", "gone")
	namespace(r.api, "foreign", "demo-app")
	namespace(r.api, "legacy", "old")
	r.api.Put("/api/v1/namespaces/unlabelled", `{"metadata":{"labels":{}}}`)
	// a project row without a file: its project was removed from the configuration
	if _, err := r.pg.EnsureProjectRows(context.Background(), []string{"old"}); err != nil {
		t.Fatal(err)
	}
	alertsDeliver(r, sigAlert("firing", "fp1", "demo-staging", alertsFiredAt, alertsNeverEnds))
	alertsDeliver(r, sigAlert("firing", "fp2", "demo-staging", "2026-09-28T20:05:00Z", alertsNeverEnds))
	if reads := alertsNamespaceReads(r); reads["demo-staging"] != 1 || len(alertsIssues(r, demoRepo)) != 2 {
		t.Fatalf("namespace reads %v, issues %d; want demo-staging read once, 2", reads, len(alertsIssues(r, demoRepo)))
	}
	alertsDeliver(r, sigAlert("firing", "fp3", "demo-prod", alertsFiredAt, alertsNeverEnds))
	if issues := alertsIssues(r, demoRepo); len(issues) != 3 || !strings.HasPrefix(issues[2], "Look into the alert 5xx rate above 5 % on demo-prod\n") {
		t.Fatalf("demo-prod: issues %q", issues)
	}
	for _, ns := range []string{"platform", "unlabelled", "stray", "foreign", "legacy", "", "Bad/../ns"} {
		if rec := r.postAlerts(sigAlert("firing", "fp-"+ns, ns, alertsFiredAt, alertsNeverEnds)); rec.Code != http.StatusOK {
			t.Fatalf("namespace %q: status %d", ns, rec.Code)
		}
	}
	if alertsAllIssues(r) != 3 || len(alertsTasks(r)) != 3 || len(alertsRows(r)) != 3 {
		t.Fatalf("unmapped alerts filed: %d issues, %d tasks, %d rows", alertsAllIssues(r), len(alertsTasks(r)), len(alertsRows(r)))
	}
	want := map[string]int{"demo-staging": 1, "demo-prod": 1, "platform": 1, "unlabelled": 1, "stray": 1, "foreign": 1, "legacy": 1}
	if reads := alertsNamespaceReads(r); !maps.Equal(reads, want) {
		t.Fatalf("namespace reads %v, want %v (none for an empty or invalid name)", reads, want)
	}
}

// An alert's namespace comes by one rule from every label form SigNoz uses.
// Each form files on the namespace's project, and its row carries the
// namespace, which a promotion's read of the project's alerts finds.
func TestAnAlertsNamespaceComesFromEveryLabelForm(t *testing.T) {
	r := newAlertRig(t, "alerts")
	for i, label := range []string{"namespace", "k8s.namespace.name", "k8s_namespace_name"} {
		a := sigAlert("firing", "fp-"+label, "", alertsFiredAt, alertsNeverEnds)
		labels := a["labels"].(map[string]string)
		delete(labels, "namespace")
		labels[label] = "demo-prod"
		alertsDeliver(r, a)
		if issues := alertsIssues(r, demoRepo); len(issues) != i+1 || !strings.HasPrefix(issues[i], "Look into the alert 5xx rate above 5 % on demo-prod\n") {
			t.Fatalf("label %s: issues %q, want issue %d in demo-prod", label, issues, i+1)
		}
	}
	both := sigAlert("firing", "fp-both", "demo-staging", alertsFiredAt, alertsNeverEnds)
	both["labels"].(map[string]string)["k8s.namespace.name"] = "demo-prod"
	alertsDeliver(r, both)
	if issues := alertsIssues(r, demoRepo); len(issues) != 4 || !strings.HasPrefix(issues[3], "Look into the alert 5xx rate above 5 % on demo-staging\n") {
		t.Fatalf("the job's label beside a query's: issues %q, want the fourth in demo-staging", issues)
	}
	for _, row := range alertsRows(r) {
		if want := map[bool]string{true: "demo-staging", false: "demo-prod"}[row.Fingerprint == "fp-both"]; row.Detail["namespace"] != want {
			t.Errorf("row %s: namespace %v, want %s", row.Fingerprint, row.Detail["namespace"], want)
		}
	}
	if got := alertsProjectAlerts(r, "demo-prod"); len(got) != 3 {
		t.Fatalf("demo-prod's promotion reads %+v, want the three alerts", got)
	}
}

// alertsProjectAlerts is GET /projects/demo-app/alerts?namespace=ns over the
// rig's alerts rows, as a promotion asks it, through a fresh handler so no
// earlier answer is cached.
func alertsProjectAlerts(r *alertRig, ns string) []factoryd.ProjectAlert {
	r.t.Helper()
	ctx := context.Background()
	if _, err := r.pg.EnsureProjectRows(ctx, []string{"demo-app"}); err != nil {
		r.t.Fatal(err)
	}
	token, hash := factoryd.NewReadToken()
	if err := r.pg.SetProjectTokens(ctx, "demo-app", factoryd.ProjectTokens{ReadTokenHash: hash}); err != nil {
		r.t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /projects/{name}/alerts", factoryd.ProjectAlertsHandler(r.pg, r.pg, r.kube, r.pg))
	req := httptest.NewRequest(http.MethodGet, "/projects/demo-app/alerts?namespace="+ns, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	var got []factoryd.ProjectAlert
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || rec.Code != http.StatusOK {
		r.t.Fatalf("GET alerts of %s = %d %s", ns, rec.Code, rec.Body)
	}
	return got
}

// A fix that did not fix: the same firing still resent 30 minutes after
// its card merged is filed once more, and only once; after a human closed
// the issue without a merge it is not.
func TestAFiringItsMergedFixDidNotEndIsFiledOnceMore(t *testing.T) {
	r := newAlertRig(t, "alerts")
	alertsDeliver(r, sigAlert("firing", "fp1", "demo-staging", alertsFiredAt, alertsNeverEnds))
	first := alertsRows(r)[0].TaskID
	alertsEnd(r, first, "failed", time.Now().Add(-31*time.Minute))
	alertsDeliver(r, sigAlert("firing", "fp1", "demo-staging", alertsFiredAt, alertsNeverEnds))
	if n := len(alertsIssues(r, demoRepo)); n != 1 {
		t.Fatalf("31 minutes after a human closed it: %d issues, want 1", n)
	}
	alertsEnd(r, first, "done", time.Now().Add(-10*time.Minute))
	alertsDeliver(r, sigAlert("firing", "fp1", "demo-staging", alertsFiredAt, alertsNeverEnds))
	if n := len(alertsIssues(r, demoRepo)); n != 1 {
		t.Fatalf("10 minutes after the card ended: %d issues, want 1", n)
	}
	ended := time.Now().Add(-31 * time.Minute)
	alertsEnd(r, first, "done", ended)
	alertsDeliver(r, sigAlert("firing", "fp1", "demo-staging", alertsFiredAt, alertsNeverEnds))
	if issues := alertsIssues(r, demoRepo); len(issues) != 2 ||
		!strings.Contains(issues[1], "\n\nThe alert still fires from the same start 30m0s after the fix of its last issue merged.\n\nSigNoz fires") {
		t.Fatalf("31 minutes after: issues %q", issues)
	}
	rows := alertsRows(r)
	if len(rows) != 2 || rows[1].Detail["refiled"] != true || rows[0].Detail["refiled"] != false {
		t.Fatalf("rows %+v", rows)
	}
	alertsEnd(r, rows[1].TaskID, "done", ended)
	alertsDeliver(r, sigAlert("firing", "fp1", "demo-staging", alertsFiredAt, alertsNeverEnds))
	if n := len(alertsIssues(r, demoRepo)); n != 2 {
		t.Fatalf("a refiled firing was filed again: %d issues", n)
	}
}

// An alert in a namespace of a project on agents none files a human-lane
// card that waits for its face with no issue, and starts nothing.
func TestAnAlertOnAProjectWithoutAgentsIsHumanWork(t *testing.T) {
	r := newAlertRig(t, "alerts")
	alertsSetProject(r, "demo-app", func(p *policy.ProjectConfig) { p.Agents = policy.AgentsNone })
	alertsDeliver(r, sigAlert("firing", "fp1", "demo-staging", alertsFiredAt, alertsNeverEnds))
	tasks := alertsTasks(r)
	if len(tasks) != 1 || tasks[0].Kind != "human" || tasks[0].Status != "waiting-agent" || tasks[0].IssueNumber != 0 ||
		len(alertsIssues(r, demoRepo)) != 0 || len(r.wf.Started()) != 0 || !slices.Equal(alertsHeldLabels(r, tasks[0].ID), []string{"human", "bug"}) {
		t.Fatalf("tasks %+v, %d issues, started %v, held labels", tasks, len(alertsIssues(r, demoRepo)), r.wf.Started())
	}
}

// An alert whose rule carries the capacity label is a human's decision even on
// a project with agents: the intake files a human-lane card and starts no
// workflow.
func TestACapacityAlertFilesAHumanCard(t *testing.T) {
	r := newAlertRig(t, "alerts")
	if got := r.tree.Projects["demo-app"].Agents; got != policy.AgentsCoder {
		t.Fatalf("project demo-app on agents %q, want coder", got)
	}
	capacity := sigAlert("firing", "fp-cap", "demo-staging", alertsFiredAt, alertsNeverEnds)
	capacity["labels"].(map[string]string)["capacity"] = "true"
	alertsDeliver(r, capacity)
	tasks := alertsTasks(r)
	if len(tasks) != 1 || tasks[0].Kind != "human" || tasks[0].Status != "waiting-agent" || len(r.wf.Started()) != 0 {
		t.Fatalf("tasks %+v, started %v", tasks, r.wf.Started())
	}
}

// The factory's own namespaces route like a project's. An alert in factory
// files a bug issue and starts its card. One in platform files a human-lane
// card with no issue and starts nothing.
func TestTheFactorysOwnNamespacesRouteLikeAProjects(t *testing.T) {
	r := newAlertRig(t, "alerts")
	alertsSeedProjects(r)
	gateway := sigAlert("firing", "fp-gw", factoryNamespace, alertsFiredAt, alertsNeverEnds)
	gateway["labels"].(map[string]string)["service.name"] = "factory-gateway"
	clickhouse := sigAlert("firing", "fp-ch", "platform", alertsFiredAt, alertsNeverEnds)
	clickhouse["labels"].(map[string]string)["alertname"] = "ClickHouse disk above 80 %"
	clickhouse["labels"].(map[string]string)["service"] = "clickhouse"
	alertsDeliver(r, gateway, clickhouse)
	codeIssues := alertsIssues(r, codeRepo)
	if len(codeIssues) != 1 || alertsAllIssues(r) != 1 {
		t.Fatalf("issues: %q on the code repository, %d in all; want one, on the code repository", codeIssues, alertsAllIssues(r))
	}
	byRepo := map[string]kernel.Task{}
	tasks := alertsTasks(r)
	for _, task := range tasks {
		byRepo[task.Repository] = task
	}
	code, infra := byRepo[codeRepo], byRepo[alertsInfraRepo]
	gwTitle, gwBody, _ := strings.Cut(codeIssues[0], "\n\n")
	chTitle, chBody, _ := strings.Cut(infra.Objective, "\n\n")
	if gwTitle != "Look into the alert 5xx rate above 5 % on factory-gateway" ||
		!strings.HasPrefix(gwBody, "Why: The alert 5xx rate above 5 % fires on factory-gateway and may point at a fault there.\n\nSummary: The agent reads the alert, finds the cause and fixes it, or shows that the alert is noise. The alert resolves once the fault is gone.\n\n---\n\nSigNoz fires the alert 5xx rate above 5 % on service factory-gateway in namespace factory of project code.\n\n"+
			"Firing since 2026-09-28T20:01:29Z. SigNoz: hxxps://signoz[.]example/alerts/overview?ruleId=r-1\n\n") ||
		chTitle != "SigNoz fires the alert “ClickHouse disk above 80 %” on clickhouse" ||
		infra.Why != "It may point at a fault on clickhouse, and the project runs no agents." ||
		!strings.Contains(chBody, "\n\nInfo: SigNoz fires the alert ClickHouse disk above 80 % on service clickhouse in namespace platform of project infra.") {
		t.Fatalf("issue\n%s\n---\ncard\n%s", codeIssues[0], infra.Objective)
	}
	if got := alertsLabels(r, codeRepo, 1); !slices.Equal(got, []string{"bug", "state/queued"}) || !slices.Equal(alertsHeldLabels(r, infra.ID), []string{"human", "bug"}) {
		t.Fatalf("labels %v, held labels %v", got, alertsHeldLabels(r, infra.ID))
	}
	if code.Kind != "agent" || code.Status != "queued" || factoryd.AuthorStanding(code) != harness.StandingTelemetry ||
		infra.Kind != "human" || infra.Status != "waiting-agent" || infra.IssueNumber != 0 || len(tasks) != 2 {
		t.Fatalf("tasks %+v", tasks)
	}
	if got := r.wf.Started(); !slices.Equal(got, []string{code.ID}) {
		t.Fatalf("started %v, want the code repository's card alone", got)
	}
	rows := map[string]factoryd.Alert{}
	for _, a := range alertsRows(r) {
		rows[a.Fingerprint] = a
	}
	if rows["fp-gw"].TaskID != code.ID || rows["fp-gw"].Detail["project"] != codeProject ||
		rows["fp-ch"].TaskID != infra.ID || rows["fp-ch"].Detail["project"] != "infra" || rows["fp-ch"].Kind != factoryd.AlertSigNoz {
		t.Fatalf("alert rows %+v", rows)
	}
}

// An alert on a deployment of the factory's own namespace reproduces at the
// commit its newest recorded roll made live, not at main's head, which may
// have moved past it; the card's work still starts from main's head, and a
// deployment no roll records reproduces at main's head too.
func TestAnAlertOnTheFactoryReproducesAtItsDeployedCommit(t *testing.T) {
	r := newAlertRig(t, "alerts")
	alertsSeedProjects(r)
	ctx := t.Context()
	at := time.Date(2026, 9, 28, 19, 0, 0, 0, time.UTC)
	for _, roll := range []factoryd.Roll{
		{SHA: "older", Image: "factory-gateway", Deployment: "factory-gateway", PushedAt: at, AppliedAt: at, LiveAt: at},
		{SHA: "live", Image: "factory-gateway", Deployment: "factory-gateway", PushedAt: at.Add(time.Hour), AppliedAt: at.Add(time.Hour), LiveAt: at.Add(time.Hour)},
	} {
		if _, err := r.pg.RecordRoll(ctx, roll); err != nil {
			t.Fatal(err)
		}
	}
	gateway := sigAlert("firing", "fp-gw", factoryNamespace, alertsFiredAt, alertsNeverEnds)
	gateway["labels"].(map[string]string)["service.name"] = "factory-gateway"
	unrolled := sigAlert("firing", "fp-other", factoryNamespace, alertsFiredAt, alertsNeverEnds)
	unrolled["labels"].(map[string]string)["alertname"] = "a slow query"
	unrolled["labels"].(map[string]string)["service.name"] = "factoryd"
	alertsDeliver(r, gateway, unrolled)
	cards := map[string]kernel.Task{}
	for _, task := range alertsTasks(r) {
		cards[strings.SplitN(task.Objective, "\n", 2)[0]] = task
	}
	head := r.fj.Branch(codeRepo, "main")
	gw := cards["Look into the alert 5xx rate above 5 % on factory-gateway"]
	if gw.ReproBase != "live" || gw.SHA != head {
		t.Errorf("the gateway's card reproduces at %q from %q, want the live roll's commit from main's head %q", gw.ReproBase, gw.SHA, head)
	}
	if other := cards["Look into the alert a slow query on factoryd"]; other.ReproBase != head {
		t.Errorf("factoryd's card reproduces at %q, want main's head %q: no roll of it is recorded", other.ReproBase, head)
	}
}
