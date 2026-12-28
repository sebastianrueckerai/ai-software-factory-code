package intake_test

import (
	"fmt"
	"testing"
	"time"
)

// jobHoldRig is a rig where the CronJob signoz-objects runs every 10 minutes
// and its Job signoz-objects-100 failed, started 3 minutes before the alert
// fired at at; it returns the CronJob's uid.
func jobHoldRig(t *testing.T, at time.Time) (*alertRig, string) {
	r := newAlertRig(t)
	alertsHumanDemo(r)
	cron := "/apis/batch/v1/namespaces/demo-staging/cronjobs/signoz-objects"
	r.api.Put(cron, `{"spec":{"schedule":"*/10 * * * *"}}`)
	obj, _ := r.api.Object(cron)
	uid := obj["metadata"].(map[string]any)["uid"].(string)
	r.api.Put("/apis/batch/v1/namespaces/demo-staging/jobs/signoz-objects-100", fmt.Sprintf(
		`{"metadata":{"ownerReferences":[{"kind":"CronJob","name":"signoz-objects","uid":%q}]},"status":{"startTime":%q}}`, uid, at.Add(-3*time.Minute).Format(time.RFC3339)))
	return r, uid
}

// The base's start fails a CronJob's run and the next run, 10 minutes on,
// succeeds. The firing at 07:05 holds until 07:17 (the 10-minute period and
// a fifth of it): a run that completed by the sweep at 07:15 drops it with
// no card and no wake.
func TestAJobFailureWhoseCronJobCompletedANewerRunOpensNoCard(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Second)
	r, uid := jobHoldRig(t, at)
	a, listed := alertsFiring("fp-job", "Job failed", "demo-staging", "demo-app", at.Format(time.RFC3339), "event", "true", "k8s.object.name", "signoz-objects-100")
	alertsDeliver(r, a)
	if len(alertsTasks(r)) != 0 || len(r.wf.Started()) != 0 {
		t.Fatalf("the firing opened %d cards before the next run: want none", len(alertsTasks(r)))
	}
	r.api.Put("/apis/batch/v1/namespaces/demo-staging/jobs/signoz-objects-110", fmt.Sprintf(
		`{"metadata":{"ownerReferences":[{"kind":"CronJob","name":"signoz-objects","uid":%q}]},"status":{"startTime":%q,"completionTime":%q}}`,
		uid, at.Add(10*time.Minute).Format(time.RFC3339), at.Add(10*time.Minute+5*time.Second).Format(time.RFC3339)))
	r.signoz.SetAlerts(listed)
	alertsSweep(r, at.Add(11*time.Minute).Format(time.RFC3339))
	rows := alertsRows(r)
	if len(alertsTasks(r)) != 0 || len(r.wf.Started()) != 0 || len(rows) != 1 || rows[0].Verdict == "" {
		t.Fatalf("after the later run: %d cards, started %v, rows %+v; want no card, no wake, the row judged", len(alertsTasks(r)), r.wf.Started(), rows)
	}
}

// A later run that did not complete opens the card once the period and its
// fifth have passed, and not before.
func TestAJobFailureWithNoCompletedLaterRunOpensOneCardAtItsDeadline(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Second)
	r, _ := jobHoldRig(t, at)
	a, listed := alertsFiring("fp-job", "Job failed", "demo-staging", "demo-app", at.Format(time.RFC3339), "event", "true", "k8s.object.name", "signoz-objects-100")
	alertsDeliver(r, a)
	r.signoz.SetAlerts(listed)
	alertsSweep(r, at.Add(11*time.Minute).Format(time.RFC3339))
	if len(alertsTasks(r)) != 0 {
		t.Fatalf("a card opened at 11 minutes, before the 12 of the schedule's period and margin")
	}
	alertsSweep(r, at.Add(12*time.Minute).Format(time.RFC3339))
	if len(alertsTasks(r)) != 1 {
		t.Fatalf("%d cards at the deadline, want one", len(alertsTasks(r)))
	}
	alertsSweep(r, at.Add(13*time.Minute).Format(time.RFC3339))
	if len(alertsTasks(r)) != 1 {
		t.Fatalf("%d cards after a second sweep, want still one", len(alertsTasks(r)))
	}
}

// Each run of a CronJob is a Job of its own, so each failed run is an alert of its
// own, held in turn. The second one joins the card of the first.
func TestTheFailedRunsOfOneCronJobShareOneCard(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Second)
	r, uid := jobHoldRig(t, at)
	first, listed := alertsFiring("fp-100", "Job failed", "demo-staging", "demo-app", at.Format(time.RFC3339), "event", "true", "k8s.object.name", "signoz-objects-100")
	alertsDeliver(r, first)
	next := at.Add(10 * time.Minute)
	r.api.Put("/apis/batch/v1/namespaces/demo-staging/jobs/signoz-objects-110", fmt.Sprintf(
		`{"metadata":{"ownerReferences":[{"kind":"CronJob","name":"signoz-objects","uid":%q}]},"status":{"startTime":%q}}`, uid, next.Add(-3*time.Minute).Format(time.RFC3339)))
	second, listed2 := alertsFiring("fp-110", "Job failed", "demo-staging", "demo-app", next.Format(time.RFC3339), "event", "true", "k8s.object.name", "signoz-objects-110")
	alertsDeliver(r, second)
	r.signoz.SetAlerts(listed, listed2)
	alertsSweep(r, at.Add(12*time.Minute).Format(time.RFC3339))
	alertsSweep(r, next.Add(12*time.Minute).Format(time.RFC3339))
	cards, rows := alertsTasks(r), alertsRows(r)
	if len(cards) != 1 || len(rows) != 2 || rows[0].TaskID != cards[0].ID || rows[1].TaskID != cards[0].ID || rows[1].Detail["issue"] == nil {
		t.Fatalf("%d cards for the rows %+v, want one card for both runs", len(cards), rows)
	}
}

// A failed Job no CronJob owns opens its card at once.
func TestAFailedJobNoCronJobOwnsOpensItsCardAtOnce(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Second)
	r := newAlertRig(t)
	alertsHumanDemo(r)
	r.api.Put("/apis/batch/v1/namespaces/demo-staging/jobs/migrate", fmt.Sprintf(`{"status":{"startTime":%q}}`, at.Add(-time.Minute).Format(time.RFC3339)))
	a, _ := alertsFiring("fp-job", "Job failed", "demo-staging", "demo-app", at.Format(time.RFC3339), "event", "true", "k8s.object.name", "migrate")
	alertsDeliver(r, a)
	if len(alertsTasks(r)) != 1 {
		t.Fatalf("%d cards, want the one a plain Job's failure opens at once", len(alertsTasks(r)))
	}
}

// A held firing SigNoz stops listing before the wait ends, with no later
// run completed, is judged at the sweep that finds it gone: its card opens
// then, once, and its row is resolved.
func TestAHeldJobFailureSigNozStopsListingIsJudgedAtTheSweepThatMissesIt(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Second)
	r, _ := jobHoldRig(t, at)
	a, _ := alertsFiring("fp-job", "Job failed", "demo-staging", "demo-app", at.Format(time.RFC3339), "event", "true", "k8s.object.name", "signoz-objects-100")
	alertsDeliver(r, a)
	alertsSweep(r, at.Add(5*time.Minute).Format(time.RFC3339))
	rows := alertsRows(r)
	if len(alertsTasks(r)) != 1 || len(rows) != 1 || rows[0].Detail["resolved_at"] == nil {
		t.Fatalf("once SigNoz stopped listing the held firing: %d cards, rows %+v; want one card and the row resolved", len(alertsTasks(r)), rows)
	}
	alertsSweep(r, at.Add(6*time.Minute).Format(time.RFC3339))
	if len(alertsTasks(r)) != 1 {
		t.Fatalf("%d cards after a second sweep, want still one", len(alertsTasks(r)))
	}
}

// A held firing judged gone by a later completed run stays gone: its
// resolve, once SigNoz stops listing it, judges nothing again, even when the
// CronJob's history limit deleted the run that completed.
func TestAJobFailureJudgedGoneOpensNoCardWhenItsResolveComesAfterTheRunIsDeleted(t *testing.T) {
	at := time.Now().UTC().Truncate(time.Second)
	r, uid := jobHoldRig(t, at)
	a, listed := alertsFiring("fp-job", "Job failed", "demo-staging", "demo-app", at.Format(time.RFC3339), "event", "true", "k8s.object.name", "signoz-objects-100")
	alertsDeliver(r, a)
	later := "/apis/batch/v1/namespaces/demo-staging/jobs/signoz-objects-110"
	r.api.Put(later, fmt.Sprintf(
		`{"metadata":{"ownerReferences":[{"kind":"CronJob","name":"signoz-objects","uid":%q}]},"status":{"startTime":%q,"completionTime":%q}}`,
		uid, at.Add(10*time.Minute).Format(time.RFC3339), at.Add(10*time.Minute+5*time.Second).Format(time.RFC3339)))
	r.signoz.SetAlerts(listed)
	alertsSweep(r, at.Add(11*time.Minute).Format(time.RFC3339))
	r.api.Delete(later)
	r.signoz.SetAlerts()
	alertsSweep(r, at.Add(15*time.Minute).Format(time.RFC3339))
	alertsSweep(r, at.Add(16*time.Minute).Format(time.RFC3339))
	rows := alertsRows(r)
	if len(alertsTasks(r)) != 0 || len(rows) != 1 || rows[0].Detail["resolved_at"] == nil {
		t.Fatalf("after the resolve: %d cards, rows %+v; want no card and the row resolved", len(alertsTasks(r)), rows)
	}
}
