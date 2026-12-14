package session_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// A session whose worker goes silent is declared dead, its row closed and
// its task moved on: the pod ends with no result from the worker, the
// session ends no_push with its death record, the live row is released and
// the pod's namespace goes, so the card is free to move on.
func TestASessionWhoseWorkerGoesSilentIsDeclaredDeadAndItsTaskMovesOn(t *testing.T) {
	w := newWorld(t)
	seed := w.fj.Commit(repo, "main", "seed the task's start", map[string]string{"notes/plan.md": "seed\n"})
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: seed, Track: "direct"})
	res, err := runWith(t, w, factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"},
		[]string{envLine(harness.Event{Kind: harness.EventModelCall, Time: time.Now()})}, nil, func(done <-chan struct{}) {
			if !pollFor(t, done, "the session's brief delivered", func() bool {
				return len(w.worker.Briefs()) > 0
			}) {
				return
			}
			w.kube.SetPodStatus(w.lastPod("t1"), "Failed", "")
		})
	if err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if res.Outcome != factoryd.OutcomeNoPush || res.Death == nil ||
		res.Death.Class != kube.DeathUnknown || res.Death.Rule != kube.RuleNone {
		t.Fatalf("result = %+v death %+v; want no_push with a death of no cluster cause", res, res.Death)
	}
	if _, ok, _ := w.pg.LiveSession(context.Background(), "t1"); ok {
		t.Fatal("the dead session's live row is still open")
	}
	if !slices.ContainsFunc(w.kube.Requests(), func(r kubetestRequest) bool {
		return r.Method == http.MethodDelete && r.Path == "/api/v1/namespaces/factory-agents-t1"
	}) {
		t.Fatal("the dead session's namespace is not deleted, its card holds it")
	}
	timeline := timelineOf(t, w, "t1")
	if !strings.Contains(timeline, `"step":"session_end"`) || !strings.Contains(timeline, `"outcome":"no_push"`) {
		t.Fatalf("the timeline does not end the session no_push:\n%s", timeline)
	}
}
