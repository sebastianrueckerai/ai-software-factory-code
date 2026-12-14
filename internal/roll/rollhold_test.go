package roll_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kubetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const rtKustomization = "/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/flux-system/kustomizations/factory"

// rtOpenPlan opens plan id (issue #n) on the code repository's main: its one
// child merged a minute ago.
func (w *rtWorld) rtOpenPlan(id string, issue int64) {
	w.t.Helper()
	ctx := context.Background()
	merged := time.Now().Add(-time.Minute)
	if err := w.store.CreateTask(ctx, kernel.Task{ID: id, IssueNumber: issue, Repository: rtCode, Kind: "agent", Track: policy.TrackPlan, Status: "running"}); err != nil {
		w.t.Fatal(err)
	}
	if err := w.store.CreateTask(ctx, kernel.Task{ID: id + "-1", Source: factoryd.SourcePlan, Parent: id, PlanKey: "a", Repository: rtCode, Kind: "agent", Track: policy.TrackDirect, Status: "merged"}); err != nil {
		w.t.Fatal(err)
	}
	if _, err := w.store.DB().ExecContext(ctx, `UPDATE tasks SET merge_commit = 'a1a1', finished_at = $2 WHERE id = $1`, id+"-1", merged); err != nil {
		w.t.Fatal(err)
	}
}

func (w *rtWorld) rtClosePlan(id string) {
	w.t.Helper()
	if _, err := w.store.Record(context.Background(), kernel.Event{Repository: rtCode, TaskID: id, Kind: factoryd.EventPlanClosed, Actor: "sebastian", At: time.Now()}); err != nil {
		w.t.Fatal(err)
	}
}

func (w *rtWorld) suspended() bool {
	w.t.Helper()
	o, ok := w.kube.Object(rtKustomization)
	if !ok {
		w.t.Fatal("the Kustomization is not in the cluster")
	}
	spec, _ := o["spec"].(map[string]any)
	got, _ := spec["suspend"].(bool)
	return got
}

// While a plan is open on main the roller opens no roll: main's newest
// commit gets factory/roll success with a held description once, the log
// says why once, and the plan's close lets the next poll roll.
func TestARollWaitsWhileAPlanIsOpenOnMainAndRollsWhenItCloses(t *testing.T) {
	w := newRtWorld(t)
	w.kube.Put(rtKustomization, `{"spec":{"suspend":false}}`)
	w.rtOpenPlan("t-plan", 40)
	sha := w.push("feature", map[string]string{"a.go": "package a\n"}, "success", true)
	w.publishCommit(sha, w.pins.with(1, "att-1", "factory-gateway"))
	w.polls(3)
	if _, ok := w.request(sha); ok {
		t.Fatalf("a roll was filed while plan #40 is open\nlog: %s", w.logged())
	}
	if st, d := w.status(sha); st != "success" || !strings.Contains(d, "held: plan #40 is open on main") {
		t.Fatalf("status = %q %q, want the held mark", st, d)
	}
	if n := strings.Count(w.logged(), "no roll until no plan is open on main"); n != 1 {
		t.Fatalf("the hold logged %d times, want once: %s", n, w.logged())
	}
	if !w.suspended() {
		t.Fatal("the factory's Kustomization runs while a plan is open on main")
	}

	w.rtClosePlan("t-plan")
	w.polls(2)
	if r, ok := w.request(sha); !ok || r.State != factoryd.RollOpened {
		t.Fatalf("request after the plan closed = %+v, %v\nlog: %s", r, ok, w.logged())
	}
	if w.suspended() {
		t.Fatal("the Kustomization stays suspended with a roll open")
	}
}

// Deploy now's commit rolls while held: the approver's press releases that
// commit alone, and a later commit stays held.
func TestTheDeployNowCommitRollsWhileAPlanHoldsMain(t *testing.T) {
	w := newRtWorld(t)
	w.kube.Put(rtKustomization, `{"spec":{"suspend":false}}`)
	w.rtOpenPlan("t-plan", 40)
	first := w.push("one", map[string]string{"a.go": "package a\n"}, "success", true)
	w.publishCommit(first, w.pins.with(1, "att-1", "factory-gateway"))
	second := w.push("two", map[string]string{"b.go": "package b\n"}, "success", true)
	w.publishCommit(second, w.pins.with(2, "att-2", "factory-gateway"))
	if err := w.store.SetDeployNow(context.Background(), rtCode, first, time.Now(), kernel.Event{}); err != nil {
		t.Fatal(err)
	}
	w.polls(2)
	if r, ok := w.request(first); !ok || r.State != factoryd.RollOpened {
		t.Fatalf("Deploy now's commit = %+v, %v\nlog: %s", r, ok, w.logged())
	}
	if _, ok := w.request(second); ok {
		t.Fatal("a commit other than Deploy now's rolled")
	}
	if st, d := w.status(second); st != "success" || !strings.Contains(d, "held:") {
		t.Fatalf("the newer commit's status = %q %q, want held", st, d)
	}
}

// A refused suspend does not stop the hold: the roller logs it once, however
// many polls it fails, and goes on holding rolls.
func TestARefusedSuspendLogsOnceAndTheHoldGoesOn(t *testing.T) {
	w := newRtWorld(t)
	w.rtOpenPlan("t-plan", 40)
	sha := w.push("feature", map[string]string{"a.go": "package a\n"}, "success", true)
	w.publishCommit(sha, w.pins.with(1, "att-1", "factory-gateway"))
	w.kube.Fail(kubetest.Status(http.StatusForbidden, "no"), kubetest.Status(http.StatusForbidden, "no"))
	w.polls(2)
	if n := strings.Count(w.logged(), "could not be suspended"); n != 1 {
		t.Fatalf("the refused suspend logged %d times, want once: %s", n, w.logged())
	}
	if _, ok := w.request(sha); ok {
		t.Fatal("a roll was filed under a hold")
	}
}

// A held mark Forgejo refuses is logged once, however many polls it fails,
// and the roll stays held.
func TestARefusedHeldMarkIsLoggedOnce(t *testing.T) {
	w := newRtWorld(t)
	w.rtOpenPlan("t-plan", 40)
	sha := w.push("feature", map[string]string{"a.go": "package a\n"}, "success", true)
	w.publishCommit(sha, w.pins.with(1, "att-1", "factory-gateway"))
	w.f.Fail("POST /api/v1/repos/{owner}/{repo}/statuses/{sha}", http.StatusInternalServerError, `{"message":"down"}`)
	w.polls(3)
	if n := strings.Count(w.logged(), "the next poll posts it again"); n != 1 {
		t.Fatalf("the refused mark logged %d times: %s", n, w.logged())
	}
	if st, _ := w.status(sha); st != "" {
		t.Fatalf("status = %q, want none while Forgejo refuses it", st)
	}
	if _, ok := w.request(sha); ok {
		t.Fatal("a roll was filed under the hold")
	}
}

// Main's runs list that Forgejo cannot answer fails the poll; the roller logs
// it once and files nothing.
func TestAFailingRunsListLogsOnceAndFilesNothing(t *testing.T) {
	w := newRtWorld(t)
	sha := w.push("feature", map[string]string{"a.go": "package a\n"}, "success", true)
	w.publishCommit(sha, w.pins.with(1, "att-1", "factory-gateway"))
	w.f.Fail("GET /api/v1/repos/{owner}/{repo}/actions/runs", http.StatusInternalServerError, `{"message":"down"}`)
	w.polls(3)
	if n := strings.Count(w.logged(), "roller: "); n < 1 {
		t.Fatalf("nothing logged: %s", w.logged())
	}
	if strings.Count(w.logged(), "actions/runs") != 1 {
		t.Fatalf("the failed read logged %d times: %s", strings.Count(w.logged(), "actions/runs"), w.logged())
	}
	if _, ok := w.request(sha); ok {
		t.Fatal("a roll was filed with the runs list down")
	}
}
