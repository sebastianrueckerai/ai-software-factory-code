package session_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const imageNotFound = `rpc error: code = NotFound desc = failed to pull and unpack image "reg/worker@sha256:abc": failed to resolve reference "reg/worker@sha256:abc": reg/worker@sha256:abc: not found`

// A session that cannot start goes to a human at once, naming the step and
// the failure, whether the worker image is missing or the worker's own start
// fails: no agent ran, so a retry would fail the same way. A pod no node
// takes is another matter: it ends not_started, which the card does not
// count as an attempt.
func TestASessionThatCannotStartEscalatesAtOnce(t *testing.T) {
	in := factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}
	task := kernel.Task{ID: "t1", Status: "running", Objective: "add a README line", Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"}

	t.Run("the worker image is missing", func(t *testing.T) {
		w := newWorld(t)
		w.task(task)
		res, err := runWithPodStatus(t, w, in, map[string]any{"phase": "Pending", "initContainerStatuses": []map[string]any{
			{"name": "clone", "state": map[string]any{"waiting": map[string]any{"reason": "ErrImagePull", "message": imageNotFound}}}}})
		if err != nil || res.Outcome != factoryd.OutcomeEscalate || !res.StartFailed ||
			!strings.Contains(res.Reason, "image pull") || !strings.Contains(res.Reason, imageNotFound) {
			t.Fatalf("result = (%+v, %v), want an escalation naming the image pull and the missing image", res, err)
		}
	})

	t.Run("the worker's start fails", func(t *testing.T) {
		w := newWorld(t)
		w.task(task)
		const cause = "start failed: clone: git clone -q http://forgejo/sf/repo.git /workspace/repo: exit status 128: fatal: repository not found"
		line, _ := json.Marshal(harness.WorkerEnvelope{Type: "result", Result: &harness.Result{Summary: cause, Step: "clone"}})
		res, err := w.run(in, string(line))
		if err != nil || res.Outcome != factoryd.OutcomeEscalate || !res.StartFailed ||
			!strings.Contains(res.Reason, "clone") || !strings.Contains(res.Reason, cause) {
			t.Fatalf("result = (%+v, %v), want an escalation naming the clone and its cause", res, err)
		}
	})

	t.Run("no node takes the pod", func(t *testing.T) {
		w := newWorld(t)
		w.task(task)
		const refusal = "0/3 nodes are available: 3 Insufficient ephemeral-storage."
		res, err := runWithPodStatus(t, w, in, map[string]any{"phase": "Pending", "conditions": []map[string]any{
			{"type": "PodScheduled", "status": "False", "reason": "Unschedulable", "message": refusal}}})
		if err != nil || res.Outcome != factoryd.OutcomeNotStarted || res.StartFailed || !strings.HasSuffix(res.Summary, refusal) {
			t.Fatalf("result = (%+v, %v), want not_started naming %q", res, err, refusal)
		}
	})
}

// The provider's content filter refusing a session's model call is a case
// for a human, who words the card again; a rate limit is no such case.
func TestAContentFilterRefusalOfASessionGoesToAHuman(t *testing.T) {
	const filter = `AI_APICallError: litellm.BadRequestError: ZaiException - {"error":{"code":"1301","message":"System detected potentially unsafe or sensitive content in input or generation."}} (status 400)`
	const limited = `AI_APICallError: rate limited (status 429)`
	for summary, want := range map[string]factoryd.SessionOutcome{filter: factoryd.OutcomeEscalate, limited: factoryd.OutcomeNoPush} {
		w := newWorld(t)
		w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line", Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
		res, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, resultLine(false, summary))
		if err != nil || res.Outcome != want || (want == factoryd.OutcomeEscalate) != (res.Kind == factoryd.CaseContentFilter) {
			t.Fatalf("summary %q: result = (%+v, %v), want %s", summary, res, err, want)
		}
	}
}

// A stale attempt, one whose session row another attempt has taken over,
// leaves the session to the newer one at its next tick: it deletes no pod
// or namespace and writes nothing to the row, so two attempts never drive
// one session.
func TestAStaleAttemptLeavesTheSessionToTheNewerOne(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line", Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	ctx := context.Background()
	_, err := runWith(t, w, factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"},
		[]string{envLine(harness.Event{Kind: harness.EventModelCall, Time: time.Now()})}, nil, func(done <-chan struct{}) {
			var row factoryd.LiveSession
			if !pollFor(t, done, "the session's row", func() bool {
				r, ok, _ := w.pg.LiveSession(ctx, "t1")
				row = r
				return ok && r.Pod != ""
			}) {
				return
			}
			if taken, err := w.pg.TakeLiveSession(ctx, "t1", row.Owner, "newer"); err != nil || !taken {
				t.Errorf("takeover: taken=%v err=%v", taken, err)
			}
		})
	if err == nil || !strings.Contains(err.Error(), "another attempt supervises the session") {
		t.Fatalf("err = %v, want the session left to the newer attempt", err)
	}
	if row, ok, _ := w.pg.LiveSession(ctx, "t1"); !ok || row.Owner != "newer" {
		t.Fatalf("row = %+v, %v; want the newer attempt's", row, ok)
	}
	if slices.ContainsFunc(w.kube.Requests(), func(r kubetestRequest) bool { return r.Method == http.MethodDelete }) {
		t.Fatal("the stale attempt deleted something of the newer attempt's session")
	}
}

// A factoryd that stops mid-session detaches: the pod, the tokens and the
// namespace stay, the row keeps the lines consumed, and the retry on the
// next factoryd reattaches to the live pod, starting none, and takes the
// result the worker wrote meanwhile as the same session's end.
func TestADetachedSessionIsReattachedByTheRetry(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line", Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	ctx := context.Background()
	in := factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}
	var stop chan struct{}
	_, err := runWith(t, w, in, []string{envLine(harness.Event{Kind: harness.EventModelCall, Time: time.Now()})},
		func(env *testsuite.TestActivityEnvironment) {
			stop = make(chan struct{})
			env.SetWorkerStopChannel(stop)
		},
		func(done <-chan struct{}) {
			if pollFor(t, done, "the session's brief delivered", func() bool { return len(w.worker.Briefs()) > 0 }) {
				close(stop)
			}
		})
	if err == nil || !strings.Contains(err.Error(), "factoryd stopping") {
		t.Fatalf("err = %v, want a retryable stop", err)
	}
	live, ok, _ := w.pg.LiveSession(ctx, "t1")
	if !ok || live.Pod == "" {
		t.Fatalf("live row = %+v (%v), want the session's pod kept", live, ok)
	}
	if slices.ContainsFunc(w.kube.Requests(), func(r kubetestRequest) bool { return r.Method == http.MethodDelete }) {
		t.Fatal("the detach deleted the pod or its namespace")
	}
	pods := len(w.podsOf("factory-agents-t1"))
	w.kube.AppendLog(w.lastPod("t1"), "\n"+pushedLine("t1", "c-wip")+"\n"+resultLine(true, "pushed")+"\n")

	res, err := runWith(t, w, in, nil, nil, func(<-chan struct{}) {})
	if err != nil || res.Outcome != factoryd.OutcomePushed || res.Commit != "c-wip" || res.SessionID != live.SessionID {
		t.Fatalf("retry = (%+v, %v), want the live session's push as its own", res, err)
	}
	if got := len(w.podsOf("factory-agents-t1")); got != pods {
		t.Fatalf("pods %d -> %d: the retry started a new pod", pods, got)
	}
}
