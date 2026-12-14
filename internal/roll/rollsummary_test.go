package roll_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// The roll's text names the images that change with their pinned
// references, the commits it carries since the last roll and the pull
// requests merged into it, with their titles.
func TestARollsSummaryNamesItsImagesCommitsAndMergedPullRequests(t *testing.T) {
	w := newRtWorld(t)
	w.f.Commit(rtCode, "b-keys", "Keys are no longer blocked", map[string]string{"keys.go": "package keys\n"})
	pr := w.f.AddPull(rtCode, "", "b-keys", "main", w.f.BotUser, "Keys are no longer blocked").Number
	merge := w.f.Commit(rtCode, "main", fmt.Sprintf("Merge pull request 'Keys are no longer blocked' (#%d) from factory-agent/x:factory/t-agent1 into main", pr), map[string]string{"keys.go": "package keys\n"})
	w.rtTask("t-keys", factoryd.SourcePlan, "merged")
	if _, err := w.store.DB().ExecContext(context.Background(), `UPDATE tasks SET pr_number = $2, merge_commit = $3, finished_at = now() WHERE id = $1`, "t-keys", pr, merge); err != nil {
		t.Fatal(err)
	}
	next := w.pins.with(1, "att-1", "factory-gateway")
	sha := w.push("direct fix", map[string]string{"b.go": "package b\n"}, "success", true)
	w.publishCommit(sha, next)
	w.polls(2)
	task, ok, err := w.store.OpenRollTask(context.Background(), rtCode)
	if err != nil || !ok {
		t.Fatalf("no roll task: %v %v\nlog: %s", ok, err, w.logged())
	}
	var summary string
	if err := w.store.DB().QueryRowContext(context.Background(), `SELECT summary FROM roll_requests WHERE task_id = $1`, task.ID).Scan(&summary); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"roll " + textutil.ShortSHA(sha) + ": factoryd, gateway\n\n",
		"images of commit " + sha,
		"\n- factoryd: " + rtRegistry + "factory-gateway@" + next["factory-gateway"].digest("factory-gateway"),
		"Commits it carries since the last roll:",
		" direct fix",
		fmt.Sprintf("\n- #%d Keys are no longer blocked", pr),
	} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary lacks %q:\n%s", want, summary)
		}
	}
	if is := w.f.Issue(rtCode, task.IssueNumber); is == nil || !strings.Contains(is.Body, "Keys are no longer blocked") {
		t.Fatalf("the roll's card does not carry the summary")
	}
}

// A plan card in the merge queue suspends the factory's Kustomization, so a
// change under k8s/ does not go live ahead of the plan; with no plan queued
// it resumes.
func TestAQueuedPlanCardSuspendsFluxAndTheEmptyQueueResumesIt(t *testing.T) {
	w := newRtWorld(t)
	w.kube.Put(rtKustomization, `{"spec":{"suspend":false}}`)
	ctx := context.Background()
	if err := w.store.CreateTask(ctx, kernel.Task{ID: "t-plan", IssueNumber: 41, Repository: rtCode, Kind: "agent", Track: "plan", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if err := w.store.CreateTask(ctx, kernel.Task{ID: "t-c", Source: factoryd.SourcePlan, Parent: "t-plan", PlanKey: "a", Repository: rtCode, Kind: "agent", Track: "direct", Status: "in-review"}); err != nil {
		t.Fatal(err)
	}
	if err := w.store.SetGate(ctx, "t-c", factoryd.GateMergeQueue, time.Now()); err != nil {
		t.Fatal(err)
	}
	w.polls(1)
	if !w.suspended() {
		t.Fatalf("Flux runs with plan #41 in the merge queue\nlog: %s", w.logged())
	}
	if !strings.Contains(w.logged(), "plan #41 has a card in the merge queue: the factory's Kustomization is suspended") {
		t.Fatalf("log: %s", w.logged())
	}
	if _, err := w.store.DB().ExecContext(ctx, `UPDATE tasks SET gate = '' WHERE id = 't-c'`); err != nil {
		t.Fatal(err)
	}
	w.polls(1)
	if w.suspended() {
		t.Fatal("Flux stays suspended with nothing queued")
	}
}

// A resume Flux refuses stops the roller's rolls, since a suspended
// Kustomization would never apply them; the poll fails and logs it once.
func TestARefusedResumeFilesNoRoll(t *testing.T) {
	w := newRtWorld(t)
	sha := w.push("feature", map[string]string{"a.go": "package a\n"}, "success", true)
	w.publishCommit(sha, w.pins.with(1, "att-1", "factory-gateway"))
	w.kube.Fail(kubetest.Status(http.StatusForbidden, "no"), kubetest.Status(http.StatusForbidden, "no"), kubetest.Status(http.StatusForbidden, "no"))
	w.polls(2)
	if _, ok := w.request(sha); ok {
		t.Fatal("a roll was filed while the resume was refused")
	}
	if n := strings.Count(w.logged(), "could not be resumed"); n != 1 {
		t.Fatalf("the refusal logged %d times, want once: %s", n, w.logged())
	}
}

// With a plan card queued, a commit that changes no image waits unjudged
// until Flux applied it; the log says so once, and the commit reads live
// once the Kustomization's applied revision is that commit.
func TestAQueuedPlanMakesACommitWaitUntilFluxAppliedIt(t *testing.T) {
	w := newRtWorld(t)
	w.kube.Put(rtKustomization, `{"spec":{"suspend":false},"status":{"lastAppliedRevision":"main@sha1:old"}}`)
	ctx := context.Background()
	if err := w.store.CreateTask(ctx, kernel.Task{ID: "t-plan", IssueNumber: 41, Repository: rtCode, Kind: "agent", Track: "plan", Status: "running"}); err != nil {
		t.Fatal(err)
	}
	if err := w.store.CreateTask(ctx, kernel.Task{ID: "t-c", Source: factoryd.SourcePlan, Parent: "t-plan", PlanKey: "a", Repository: rtCode, Kind: "agent", Track: "direct", Status: "in-review"}); err != nil {
		t.Fatal(err)
	}
	if err := w.store.SetGate(ctx, "t-c", factoryd.GateMergeQueue, time.Now()); err != nil {
		t.Fatal(err)
	}
	sha := w.push("docs", map[string]string{"README.md": "more\n"}, "success", true)
	w.publishCommit(sha, w.pins)
	w.polls(3)
	if _, ok := w.request(sha); ok {
		t.Fatalf("the commit was judged before Flux applied it\nlog: %s", w.logged())
	}
	if n := strings.Count(w.logged(), "changed no image: it waits until Flux applied it"); n != 1 {
		t.Fatalf("the wait logged %d times: %s", n, w.logged())
	}
	w.kube.Put(rtKustomization, `{"spec":{"suspend":false},"status":{"lastAppliedRevision":"main@sha1:`+sha+`"}}`)
	w.polls(2)
	if r, ok := w.request(sha); !ok || r.State != factoryd.RollSkipped {
		t.Fatalf("request = %+v, %v; want skipped once Flux applied it\nlog: %s", r, ok, w.logged())
	}
}
