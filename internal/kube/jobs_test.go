package kube_test

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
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
	want := []factoryd.CronJobState{
		{Kind: factoryd.KindCronJob, Namespace: "forgejo", Name: "forgejo-dump", Schedule: "30 2 * * *", Suspended: true,
			LastScheduled: at("2026-10-15T02:30:00Z"), LastSuccessful: at("2026-10-15T02:31:10Z")},
		{Kind: factoryd.KindCronJob, Namespace: "forgejo", Name: "never", Schedule: "0 * * * *"},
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
	want := []factoryd.CronJobState{{Kind: factoryd.KindScheduledBackup, Namespace: "platform", Name: "sf-cluster-daily", Schedule: "0 30 2 * * *",
		LastScheduled: at("2026-10-15T02:30:00Z")}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("ScheduledBackups = %+v, %v", got, err)
	}
	if got[0].RecordsSuccess() {
		t.Error("a ScheduledBackup records no success")
	}
}

// ClusterJobs reads platform, factory and forgejo unless told other
// namespaces, in order, each namespace's CronJobs before its
// ScheduledBackups. A failed read fails the whole, naming the namespace.
func TestClusterJobsReadTheirNamespacesInOrder(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/apis/postgresql.cnpg.io/v1/namespaces/platform/scheduledbackups/backup", `{"spec":{"schedule":"0 0 3 * * *"}}`)
	s.Put("/apis/batch/v1/namespaces/platform/cronjobs/openbao-config", `{"spec":{"schedule":"*/10 * * * *"}}`)
	s.Put("/apis/batch/v1/namespaces/factory/cronjobs/facts", `{"spec":{"schedule":"0 4 * * *"}}`)
	s.Put("/apis/batch/v1/namespaces/forgejo/cronjobs/dump", `{"spec":{"schedule":"30 2 * * *"}}`)
	s.Put("/apis/batch/v1/namespaces/signoz/cronjobs/other", `{"spec":{"schedule":"0 * * * *"}}`)
	k := client(t, s)
	names := func(jobs factoryd.ClusterJobs) []string {
		t.Helper()
		got, err := jobs.CronJobs(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		var n []string
		for _, j := range got {
			n = append(n, j.Namespace+"/"+j.Name)
		}
		return n
	}
	if got := names(factoryd.ClusterJobs{Kube: k}); !reflect.DeepEqual(got, []string{"platform/openbao-config", "platform/backup", "factory/facts", "forgejo/dump"}) {
		t.Errorf("default namespaces: %v", got)
	}
	if got := names(factoryd.ClusterJobs{Kube: k, Namespaces: []string{"signoz", "forgejo"}}); !reflect.DeepEqual(got, []string{"signoz/other", "forgejo/dump"}) {
		t.Errorf("signoz and forgejo: %v", got)
	}
	s.Fail(kubetest.Status(403, "no"))
	if _, err := (factoryd.ClusterJobs{Kube: k}).CronJobs(context.Background()); err == nil || !strings.HasPrefix(err.Error(), "cronjobs of platform: ") || !errors.Is(err, factoryd.ErrForbidden) {
		t.Errorf("a refused CronJob read: %v", err)
	}
	s.Fail(nil, kubetest.Status(403, "no"))
	if _, err := (factoryd.ClusterJobs{Kube: k}).CronJobs(context.Background()); err == nil || !strings.HasPrefix(err.Error(), "scheduled backups of platform: ") {
		t.Errorf("a refused backup read: %v", err)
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
	want := []factoryd.JobState{
		{Name: "dump-1", Namespace: "forgejo", Owner: factoryd.JobOwner{Name: "forgejo-dump", UID: "cj-1"},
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

func TestACronJobsUIDIsItsCurrentOne(t *testing.T) {
	s := kubetest.New(t)
	s.Put("/apis/batch/v1/namespaces/forgejo/cronjobs/forgejo-dump", `{"metadata":{"uid":"cj-2"},"spec":{}}`)
	k := client(t, s)
	if uid, err := k.CronJobUID(context.Background(), "forgejo", "forgejo-dump"); err != nil || uid != "cj-2" {
		t.Fatalf("CronJobUID = %q, %v", uid, err)
	}
	if _, err := k.CronJobUID(context.Background(), "forgejo", "gone"); !errors.Is(err, kernel.ErrNotFound) {
		t.Fatalf("a gone CronJob: %v", err)
	}
}

func TestListsOfJobsFailWithTheirRead(t *testing.T) {
	s := kubetest.New(t)
	k := client(t, s)
	for name, read := range map[string]func() error{
		"cronjobs":          func() error { _, err := k.CronJobs(context.Background(), "x"); return err },
		"scheduled backups": func() error { _, err := k.ScheduledBackups(context.Background(), "x"); return err },
	} {
		s.Fail(kubetest.Status(500, "down"))
		if err := read(); err == nil {
			t.Errorf("%s: a failed list answered", name)
		}
	}
}
