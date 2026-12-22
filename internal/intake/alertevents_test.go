package intake_test

import (
	"context"
	"fmt"
	"testing"
)

// A failed run's card closes once its CronJob completed a later run, read
// through the list factoryd's ClusterRole grants: the failed Job
// signoz-objects-29965810 is gone, so the CronJob signoz-objects (its uid,
// listed by name) and the alert's start at 14:22:33 stand for it, and
// signoz-objects-29965850, owned by that uid, started 14:50:00 and completed
// 14:50:05, closes the card. No request reads one CronJob by its name.
func TestAJobFailedCardClosesThroughTheListOfItsCronJob(t *testing.T) {
	r := newAlertRig(t)
	alertsHumanDemo(r)
	a, _ := alertsFiring("fp-job", "Job failed", "demo-staging", "demo-app", "2026-12-22T14:22:33Z",
		"event", "true", "k8s.object.name", "signoz-objects-29965810")
	alertsDeliver(r, a)
	cron := "/apis/batch/v1/namespaces/demo-staging/cronjobs/signoz-objects"
	r.api.Put(cron, `{}`)
	obj, _ := r.api.Object(cron)
	uid := obj["metadata"].(map[string]any)["uid"].(string)
	r.api.Put("/apis/batch/v1/namespaces/demo-staging/jobs/signoz-objects-29965850", fmt.Sprintf(
		`{"metadata":{"ownerReferences":[{"kind":"CronJob","name":"signoz-objects","uid":%q}]},"status":{"startTime":"2026-12-22T14:50:00Z","completionTime":"2026-12-22T14:50:05Z"}}`, uid))
	if err := r.alerts.CloseGoneEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	if card := alertsTasks(r)[0]; card.Status != "closed" {
		t.Fatalf("the card is %s, want closed by the CronJob's later run", card.Status)
	}
	for _, q := range r.api.Requests() {
		if q.Method == "GET" && q.Path == cron {
			t.Fatalf("a request read the CronJob by its name: %s %s", q.Method, q.Path)
		}
	}
}
