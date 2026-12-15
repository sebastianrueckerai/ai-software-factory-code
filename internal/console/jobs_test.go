package console

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// fakeJobs answers the cluster's jobs, or err.
type fakeJobs struct {
	rows []kube.CronJobState
	err  error
}

func (f fakeJobs) CronJobs(context.Context) ([]kube.CronJobState, error) { return f.rows, f.err }

// jobsSection is the page's section of the cluster's jobs, "" without one.
func jobsSection(page string) string {
	i := strings.Index(page, `<section class="ro" aria-labelledby="jobs">`)
	if i < 0 {
		return ""
	}
	return page[i : i+strings.Index(page[i:], "</section>")]
}

// testJobs are a backup, a suspended dump that last succeeded two days
// ago, and a job never run, its cron one the factory cannot word.
func testJobs(ran, dumped time.Time) []kube.CronJobState {
	return []kube.CronJobState{
		{Kind: kube.KindScheduledBackup, Namespace: "platform", Name: "sf-cluster-daily", Schedule: "0 0 2 * * *", LastScheduled: ran},
		{Kind: kube.KindCronJob, Namespace: "platform", Name: "openbao-config", Schedule: "*/10 * * * *"},
		{Kind: kube.KindCronJob, Namespace: "forgejo", Name: "forgejo-dump", Schedule: "30 2 * * *", Suspended: true,
			LastScheduled: ran, LastSuccessful: dumped},
	}
}

// The Resources page lists the cluster's jobs after the projects, read-only. Each
// shows its schedule in words and its last run as a coarse age. Without the port the
// page has no such section.
func TestResourcesPageListsTheClustersJobs(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	if page := r.do(httptest.NewRequest(http.MethodGet, "/resources", nil), ck).Body.String(); strings.Contains(page, "Jobs of the cluster") {
		t.Fatal("the page lists jobs without the port")
	}
	now := time.Now()
	ran, dumped := now.Add(-3*time.Hour-10*time.Minute), now.Add(-50*time.Hour)
	r.c.cfg.Jobs = fakeJobs{rows: testJobs(ran, dumped)}
	rec := r.do(httptest.NewRequest(http.MethodGet, "/resources", nil), ck)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /resources = %d: %s", rec.Code, rec.Body)
	}
	page := rec.Body.String()
	jobs := jobsSection(page)
	if jobs == "" || strings.Index(page, "Jobs of the cluster") < strings.LastIndex(page, `<section class="project"`) {
		t.Fatalf("no jobs section after the projects:\n%s", page)
	}
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	// a run's age carries its moment in its title, in Europe/Berlin until
	// the browser reads it in its own zone
	aged := func(t time.Time, age string) string {
		return `<td><time datetime="` + t.UTC().Format(time.RFC3339) + `" data-layout="2006-01-02 15:04 MST" title="` + t.In(berlin).Format("2006-01-02 15:04 MST") + `">` + age + `</time></td>`
	}
	for _, want := range []string{
		`<h3 id="jobs">Jobs of the cluster</h3>`,
		`<table aria-label="The cluster's scheduled jobs by namespace">`,
		`<th scope="col">Name</th><th scope="col">Kind</th><th scope="col">Namespace</th><th scope="col">Schedule</th>` +
			`<th scope="col">Last run</th><th scope="col">Last ok</th><th scope="col">Suspended</th>`,
		`<tr><td>sf-cluster-daily</td><td>ScheduledBackup</td><td>platform</td><td title="0 0 2 * * *">daily 02:00 UTC</td>` +
			aged(ran, "3 h ago") + `<td>not reported</td><td>no</td></tr>`,
		`<tr><td>openbao-config</td><td>CronJob</td><td>platform</td><td title="*/10 * * * *">*/10 * * * * UTC</td><td>never</td><td>never</td><td>no</td></tr>`,
		`<tr><td>forgejo-dump</td><td>CronJob</td><td>forgejo</td><td title="30 2 * * *">daily 02:30 UTC</td>` +
			aged(ran, "3 h ago") + aged(dumped, "2 d ago") + `<td>yes</td></tr>`,
	} {
		if !strings.Contains(jobs, want) {
			t.Errorf("the jobs section lacks %q:\n%s", want, jobs)
		}
	}
	if strings.Contains(jobs, "<form") || strings.Contains(jobs, "<button") {
		t.Errorf("the jobs section acts:\n%s", jobs)
	}
}
