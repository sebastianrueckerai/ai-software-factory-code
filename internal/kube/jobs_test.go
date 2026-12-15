package kube_test

import (
	"context"
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
)

// CronJobs reads a namespace's batch/v1 CronJobs: schedule and suspension
// from the spec, the last schedule and success from the status, zero for
// one never scheduled.
func TestCronJobsReadTheirScheduleAndLastRuns(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/apis/batch/v1/namespaces/forgejo/cronjobs/forgejo-dump", `{"spec":{"schedule":"30 2 * * *","suspend":true},`+
		`"status":{"lastScheduleTime":"2026-10-15T02:30:00Z","lastSuccessfulTime":"2026-10-15T02:31:10Z"}}`)
	s.Put("/apis/batch/v1/namespaces/forgejo/cronjobs/never", `{"spec":{"schedule":"0 * * * *"}}`)
	s.Put("/apis/batch/v1/namespaces/platform/cronjobs/other", `{"spec":{"schedule":"0 * * * *"}}`)
	got, err := client(t, s).CronJobs(context.Background(), "forgejo")
	want := []kube.CronJobState{
		{Kind: kube.KindCronJob, Namespace: "forgejo", Name: "forgejo-dump", Schedule: "30 2 * * *", Suspended: true,
			LastScheduled: at("2026-10-15T02:30:00Z"), LastSuccessful: at("2026-10-15T02:31:10Z")},
		{Kind: kube.KindCronJob, Namespace: "forgejo", Name: "never", Schedule: "0 * * * *"},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("CronJobs = %+v, %v\nwant %+v", got, err, want)
	}
	if !got[0].RecordsSuccess() {
		t.Error("a CronJob records its success")
	}
}

// A CNPG ScheduledBackup has a six-field cron and records no success, so
// its LastSuccessful stays zero and the listing says so.
func TestAScheduledBackupRecordsNoSuccess(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/apis/postgresql.cnpg.io/v1/namespaces/platform/scheduledbackups/sf-cluster-daily", `{"spec":{"schedule":"0 30 2 * * *"},`+
		`"status":{"lastScheduleTime":"2026-10-15T02:30:00Z","lastBackupTime":"2026-10-15T02:31:00Z"}}`)
	got, err := client(t, s).ScheduledBackups(context.Background(), "platform")
	want := []kube.CronJobState{{Kind: kube.KindScheduledBackup, Namespace: "platform", Name: "sf-cluster-daily", Schedule: "0 30 2 * * *",
		LastScheduled: at("2026-10-15T02:30:00Z")}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ScheduledBackups = %+v, %v", got, err)
	}
	if got[0].RecordsSuccess() {
		t.Error("a ScheduledBackup records no success")
	}
}

// Jobs lists a namespace's Jobs with their CronJob owner, start and
// completion; a Job without a start time starts at its creation.
func TestJobsReadTheirOwnerAndTimes(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/apis/batch/v1/namespaces/forgejo/jobs/dump-1", `{"metadata":{"creationTimestamp":"2026-10-29T02:30:00Z",`+
		`"ownerReferences":[{"kind":"Other","name":"x","uid":"ux"},{"kind":"CronJob","name":"forgejo-dump","uid":"cj-1"}]},`+
		`"status":{"startTime":"2026-10-29T02:30:05Z","completionTime":"2026-10-29T02:31:10Z"}}`)
	s.Put("/apis/batch/v1/namespaces/forgejo/jobs/manual", `{"metadata":{"creationTimestamp":"2026-10-29T03:00:00Z"}}`)
	k := client(t, s)
	got, err := k.Jobs(context.Background(), "forgejo")
	want := []kube.JobState{
		{Name: "dump-1", Namespace: "forgejo", Owner: kube.JobOwner{Name: "forgejo-dump", UID: "cj-1"},
			Started: at("2026-10-29T02:30:05Z"), Completed: at("2026-10-29T02:31:10Z")},
		{Name: "manual", Namespace: "forgejo", Started: at("2026-10-29T03:00:00Z")},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("Jobs = %+v, %v\nwant %+v", got, err, want)
	}
	s.Fail(kubetest.Status(500, "down"))
	if _, err := k.Jobs(context.Background(), "forgejo"); err == nil {
		t.Fatal("a failed list answered jobs")
	}
}
