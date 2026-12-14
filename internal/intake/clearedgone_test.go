package intake_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// clearedEventCards is an alert rig whose project runs no agents, one
// event alert of rule name per fingerprint posted in demo-staging, its
// object the name it maps to: each files a held human card.
func clearedEventCards(t *testing.T, name string, objects map[string]string) *alertRig {
	t.Helper()
	r := newAlertRig(t, "cleared")
	clearedNoAgents(r)
	for _, fp := range slices.Sorted(maps.Keys(objects)) {
		clearedPost(t, r, clearedEventAlert(name, fp, "2026-10-28T16:34:31Z", objects[fp]))
	}
	return r
}

// clearedJob stores Job name in demo-staging on the cluster: owned by
// the CronJob cron (kind CronJob, uid uid; none when cron is ""), created
// at created, its status as statusJSON.
func clearedJob(r *alertRig, name, kind, cron, uid, created, statusJSON string) {
	owners := ""
	if cron != "" {
		owners = fmt.Sprintf(`,"ownerReferences":[{"kind":%q,"name":%q,"uid":%q}]`, kind, cron, uid)
	}
	r.api.Put("/apis/batch/v1/namespaces/demo-staging/jobs/"+name,
		fmt.Sprintf(`{"metadata":{"creationTimestamp":%q%s},"status":%s}`, created, owners, statusJSON))
}

// clearedLists counts the GET requests to path on the cluster from request
// from on.
func clearedLists(r *alertRig, from int, path string) int {
	n := 0
	for _, q := range r.api.Requests()[from:] {
		if q.Method == http.MethodGet && q.Path == path {
			n++
		}
	}
	return n
}

// A Job failed card ends when a later run of its CronJob completes, owned by
// the same CronJob (kind, name and uid) and started after the failed Job; a
// Job with no startTime starts at its creation. When the failed Job is gone,
// the CronJob's uid stands for it and a run counts once it started after the
// alert began. An earlier run, another uid, an active run, a run owned by no
// CronJob, a CronJob that is gone and another rule leave their cards waiting.
func TestAJobFailedCardClosesWhenItsCronJobRunsAgain(t *testing.T) {
	ctx := context.Background()
	r := clearedEventCards(t, "Job failed", map[string]string{
		"fp-done": "forgejo-dump-29885910", "fp-slow": "push-mirrors-29885910", "fp-look": "build-29885910", "fp-gone": "orphan-29885910",
		"fp-created": "alpha-29885910", "fp-active": "beta-29885910", "fp-jobowned": "gamma-29885910",
		"fp-later": "cleanup-29885910", "fp-before": "sweep-29885910", "fp-recreated": "rotate-29885910",
	})
	clearedPost(t, r, clearedEventAlert("5xx rate above 5 %", "fp-other", "2026-10-28T16:34:31Z", "forgejo-dump-29885910"))
	started := func(start, done string) string {
		if done == "" {
			return fmt.Sprintf(`{"startTime":%q}`, start)
		}
		return fmt.Sprintf(`{"startTime":%q,"completionTime":%q}`, start, done)
	}
	for _, j := range []struct{ name, kind, cron, uid, created, status string }{
		{"forgejo-dump-29885910", "CronJob", "forgejo-dump", "u1", "2026-10-28T16:30:00Z", started("2026-10-28T16:30:00Z", "")},
		{"forgejo-dump-29888790", "CronJob", "forgejo-dump", "u1", "2026-10-30T02:30:00Z", started("2026-10-30T02:30:00Z", "2026-10-30T02:31:00Z")},
		{"forgejo-dump-29887350", "CronJob", "forgejo-dump", "u1", "2026-10-29T02:30:00Z", started("2026-10-29T02:30:00Z", "2026-10-29T02:31:00Z")},
		{"push-mirrors-29885910", "CronJob", "push-mirrors", "u2", "2026-10-28T16:30:00Z", started("2026-10-28T16:30:00Z", "")},
		{"push-mirrors-29884470", "CronJob", "push-mirrors", "u2", "2026-10-28T02:30:00Z", started("2026-10-28T02:30:00Z", "2026-10-28T17:00:00Z")},
		{"build-29885910", "CronJob", "build", "u3", "2026-10-28T16:30:00Z", started("2026-10-28T16:30:00Z", "")},
		{"build-29887350", "", "", "", "2026-10-29T02:30:00Z", started("2026-10-29T02:30:00Z", "2026-10-29T02:31:00Z")},
		{"build-29887351", "CronJob", "build", "u4", "2026-10-29T02:30:00Z", started("2026-10-29T02:30:00Z", "2026-10-29T02:31:00Z")},
		{"alpha-29885910", "CronJob", "alpha", "u5", "2026-10-28T16:30:00Z", started("2026-10-28T16:30:00Z", "")},
		{"alpha-29887350", "CronJob", "alpha", "u5", "2026-10-29T02:30:00Z", `{"completionTime":"2026-10-29T02:31:00Z"}`},
		{"beta-29885910", "CronJob", "beta", "u6", "2026-10-28T16:30:00Z", started("2026-10-28T16:30:00Z", "")},
		{"beta-29887350", "CronJob", "beta", "u6", "2026-10-29T02:30:00Z", started("2026-10-29T02:30:05Z", "")},
		{"gamma-29885910", "CronJob", "gamma", "u7", "2026-10-28T16:30:00Z", started("2026-10-28T16:30:00Z", "")},
		{"gamma-29887350", "Job", "gamma", "u7", "2026-10-29T02:30:00Z", started("2026-10-29T02:30:05Z", "2026-10-29T02:31:00Z")},
		{"cleanup-29884470", "CronJob", "cleanup", "c1", "2026-10-28T02:30:00Z", started("2026-10-28T02:30:00Z", "2026-10-28T02:31:00Z")},
		{"cleanup-29887350", "CronJob", "cleanup", "c1", "2026-10-29T02:30:00Z", started("2026-10-29T02:30:00Z", "2026-10-29T02:31:00Z")},
		{"sweep-29884470", "CronJob", "sweep", "s1", "2026-10-28T16:00:00Z", started("2026-10-28T16:00:00Z", "2026-10-28T17:00:00Z")},
		{"rotate-29887350", "CronJob", "rotate", "r1", "2026-10-29T02:30:00Z", started("2026-10-29T02:30:00Z", "2026-10-29T02:31:00Z")},
	} {
		clearedJob(r, j.name, j.kind, j.cron, j.uid, j.created, j.status)
	}
	for cron, uid := range map[string]string{"cleanup": "c1", "sweep": "s1", "rotate": "r2"} {
		r.api.Put("/apis/batch/v1/namespaces/demo-staging/cronjobs/"+cron, fmt.Sprintf(`{"metadata":{"uid":%q}}`, uid))
	}
	from, calls := len(r.api.Requests()), len(r.fj.Requests())
	if err := r.alerts.CloseGoneEvents(ctx); err != nil {
		t.Fatal(err)
	}
	status, ids := clearedStates(t, r)
	want := map[string]string{"fp-done": "closed", "fp-slow": "waiting-agent", "fp-look": "waiting-agent", "fp-gone": "waiting-agent",
		"fp-created": "closed", "fp-active": "waiting-agent", "fp-jobowned": "waiting-agent",
		"fp-later": "closed", "fp-before": "waiting-agent", "fp-recreated": "waiting-agent", "fp-other": "waiting-agent"}
	if !reflect.DeepEqual(status, want) {
		t.Fatalf("task states %v, want %v", status, want)
	}
	for fp, note := range map[string]string{
		"fp-done":    "The CronJob forgejo-dump ran again after the failed Job forgejo-dump-29885910: Job forgejo-dump-29887350 completed at 2026-10-29T02:31:00Z. The card closes.",
		"fp-created": "The CronJob alpha ran again after the failed Job alpha-29885910: Job alpha-29887350 completed at 2026-10-29T02:31:00Z. The card closes.",
		"fp-later":   "The CronJob cleanup ran again after the failed Job cleanup-29885910: Job cleanup-29887350 completed at 2026-10-29T02:31:00Z. The card closes.",
	} {
		if got := clearedCloses(t, r, ids[fp]); !slices.Equal(got, []string{note}) {
			t.Errorf("%s: factory closes %q, want %q", fp, got, note)
		}
		if rows := clearedEvents(t, r, ids[fp], kernel.EventQuestionWithdrawn); len(rows) != 0 {
			t.Errorf("%s: a completed Job's close wrote %+v, want no withdrawal row", fp, rows)
		}
	}
	if n := clearedIssueCalls(r, calls); n != 0 {
		t.Errorf("%d calls to the issues, want no forge call: the cards are held", n)
	}
	if n := clearedLists(r, from, "/apis/batch/v1/namespaces/demo-staging/jobs"); n != 1 {
		t.Fatalf("lists of demo-staging's Jobs = %d, want 1 for the pass", n)
	}
	if err := r.alerts.CloseGoneEvents(ctx); err != nil || len(clearedCloses(t, r, ids["fp-done"])) != 1 {
		t.Fatalf("second pass: %v, factory closes %q", err, clearedCloses(t, r, ids["fp-done"]))
	}
}

// A Volume claim not provisioned card ends once its claim is bound or gone,
// and its live ask is withdrawn. A claim still Pending or a card a human
// touched leaves its card waiting.
func TestAClaimCardClosesWhenItsClaimIsBoundOrGone(t *testing.T) {
	ctx := context.Background()
	r := clearedEventCards(t, "Volume claim not provisioned", map[string]string{"fp-bound": "data-0", "fp-gone": "data-1", "fp-pending": "data-2", "fp-touched": "data-3"})
	clearedPost(t, r, clearedEventAlert("Job failed", "fp-job", "2026-10-28T16:34:31Z", "data-0"))
	_, ids := clearedStates(t, r)
	clearedFace(t, r, ids["fp-bound"])
	bound := clearedTask(t, r, ids["fp-bound"]).IssueNumber
	if _, err := r.pg.InsertIntakeEvent(ctx, factoryd.IntakeEvent{TaskID: ids["fp-touched"], Kind: "issue_comment", Author: writer, CommentID: 5}); err != nil {
		t.Fatal(err)
	}
	for name, phase := range map[string]string{"data-0": "Bound", "data-2": "Pending", "data-3": "Bound"} {
		r.api.Put("/api/v1/namespaces/demo-staging/persistentvolumeclaims/"+name, fmt.Sprintf(`{"status":{"phase":%q}}`, phase))
	}
	from := len(r.api.Requests())
	for range 2 {
		if err := r.alerts.CloseGoneEvents(ctx); err != nil {
			t.Fatal(err)
		}
	}
	status, _ := clearedStates(t, r)
	want := map[string]string{"fp-bound": "closed", "fp-gone": "closed", "fp-pending": "waiting-agent", "fp-touched": "waiting-agent", "fp-job": "waiting-agent"}
	if !reflect.DeepEqual(status, want) {
		t.Fatalf("task states %v, want %v", status, want)
	}
	if want := []string{"The volume claim data-0 in demo-staging is bound. The card closes."}; !slices.Equal(clearedComments(r, bound), want) || clearedState(r, bound) != "closed" {
		t.Errorf("the faced card: comments %q, issue %s; want %q and the issue closed", clearedComments(r, bound), clearedState(r, bound), want)
	}
	if got, want := clearedCloses(t, r, ids["fp-gone"]), []string{"The volume claim data-1 in demo-staging is gone. The card closes."}; !slices.Equal(got, want) {
		t.Errorf("the held card: factory closes %q, want %q", got, want)
	}
	if rows := clearedEvents(t, r, ids["fp-bound"], kernel.EventQuestionWithdrawn); len(rows) != 1 {
		t.Errorf("the faced card's close wrote %d withdrawal rows, want 1", len(rows))
	}
	if row := clearedRow(t, r, "fp-touched"); row.Detail["touched"] != true {
		t.Errorf("the touched card's row %+v, want it marked touched", row)
	}
	if n := clearedLists(r, from, "/api/v1/namespaces/demo-staging/persistentvolumeclaims"); n != 2 {
		t.Errorf("lists of demo-staging's claims = %d, want one a pass", n)
	}
}

// A HelmRelease card ends once Flux reads the HelmRelease Ready for its
// generation, or once it is gone. One Ready only for an older generation
// leaves its card waiting.
func TestAHelmReleaseCardClosesWhenFluxReadsItReady(t *testing.T) {
	r := clearedEventCards(t, "HelmRelease failed or went back", map[string]string{"fp-ready": "web", "fp-older": "api", "fp-failed": "db", "fp-gone": "cache"})
	for name, release := range map[string]string{
		"web": `{"metadata":{"generation":3},"status":{"conditions":[{"type":"Ready","status":"True","observedGeneration":3,"lastTransitionTime":"2026-11-26T04:21:00Z"}],
			"history":[{"lastDeployed":"2026-11-26T04:20:00Z"}]}}`,
		"api": `{"metadata":{"generation":4},"status":{"conditions":[{"type":"Ready","status":"True","observedGeneration":3,"lastTransitionTime":"2026-11-26T04:21:00Z"}],
			"history":[{"lastDeployed":"2026-11-26T04:20:00Z"}]}}`,
		"db": `{"metadata":{"generation":2},"status":{"conditions":[{"type":"Ready","status":"False","observedGeneration":2,"lastTransitionTime":"2026-11-26T04:16:00Z","message":"upgrade retries exhausted"}],
			"history":[{"lastDeployed":"2026-11-26T04:14:00Z"}]}}`,
	} {
		r.api.Put("/apis/helm.toolkit.fluxcd.io/v2/namespaces/demo-staging/helmreleases/"+name, release)
	}
	if err := r.alerts.CloseGoneEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	status, ids := clearedStates(t, r)
	want := map[string]string{"fp-ready": "closed", "fp-older": "waiting-agent", "fp-failed": "waiting-agent", "fp-gone": "closed"}
	if !reflect.DeepEqual(status, want) {
		t.Fatalf("task states %v, want %v", status, want)
	}
	for fp, note := range map[string]string{"fp-ready": "Flux reads the HelmRelease web in demo-staging Ready since 2026-11-26T04:21:00Z. The card closes.",
		"fp-gone": "The HelmRelease cache in demo-staging is gone. The card closes."} {
		if got := clearedCloses(t, r, ids[fp]); !slices.Equal(got, []string{note}) {
			t.Errorf("%s: factory closes %q, want %q", fp, got, note)
		}
	}
}
