package gates_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.temporal.io/sdk/temporal"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

const g5imageNotFound = `rpc error: code = NotFound desc = failed to pull and unpack image "reg/worker@sha256:abc": failed to resolve reference "reg/worker@sha256:abc": reg/worker@sha256:abc: not found`

// g5guards is a plan of the test criteria ids with an opened proof each, whose files the head holds.
func (g *gateRig) g5guards(ids ...string) (factoryd.Plan, []factoryd.PlanProof) {
	names := map[string]string{"green_login": "TestLogin", "state_guard": "TestState", "db_guard": "TestDB"}
	suites := map[string]string{"green_login": "internal/auth", "state_guard": "internal/state", "db_guard": "internal/store"}
	var criteria []factoryd.PlanCriterion
	var rows []factoryd.PlanProof
	files := map[string]string{}
	for i, id := range ids {
		path := suites[id] + "/" + id + "_test.go"
		criteria = append(criteria, testCriterion(id))
		rows = append(rows, factoryd.PlanProof{Idx: i + 1, Origin: factoryd.ProofOriginCriterion, Criterion: id, ID: id, Suite: suites[id], Name: names[id],
			Path: path, Code: "package " + id, State: factoryd.ProofOpened})
		files[path] = "package " + id
	}
	g.g5commit(files)
	return gateRigCriteria(criteria...), rows
}

// g5GuardRig is a rig whose plan is the opened guards ids, with the head holding their files.
func g5GuardRig(t *testing.T, change func(*factoryd.RunnerConfig), ids ...string) *gateRig {
	t.Helper()
	r := gateRigBase(t, false, change)
	plan, rows := r.g5guards(ids...)
	r.plan(plan, rows...)
	r.card("integ", "in-review")
	return r
}

func TestAProofsPodThatTakesNoListFailsTheGateAndTheActivityRunsAgain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		ended  bool
		want   string
		posts  int
	}{
		{"a bad list", http.StatusBadRequest, false, "worker answered 400", 1},
		{"a wrong bearer", http.StatusUnauthorized, false, "worker answered 401", 1},
		{"an ended pod", http.StatusNoContent, true, "is Succeeded: it has ended", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newGateRig(t, g5Plan6(), g5Rows6()...)
			r.worker.mu.Lock()
			r.worker.status = tc.status
			r.worker.mu.Unlock()
			if tc.ended {
				r.cluster.script(proofsPodScript{status: `{"phase":"Succeeded","podIP":"127.0.0.1"}`})
			}
			r.g5commit(map[string]string{"acceptance/group_open_test.go": "package acceptance"})
			r.fj.AddStatus(repoFull, r.head, "pr / check", "success")
			_, err := r.gate()
			if err == nil || !strings.Contains(err.Error(), "hand the proofs pod its list: ") || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want the failed post: %s", err, tc.want)
			}
			if len(r.worker.lists) != tc.posts {
				t.Fatalf("%d posts of the list, want %d", len(r.worker.lists), tc.posts)
			}
			if rows, c := r.verdicts("t1"), r.comments(); len(rows) != 0 || len(c) != 0 || strings.Contains(r.timeline(), `"step":"gate_criteria"`) {
				t.Fatalf("rows %+v, comments %q: want nothing landed", rows, c)
			}
		})
	}
}

func TestAListPastTheWorkersBoundFailsTheGateForGoodAndStartsNoPod(t *testing.T) {
	row := storedCriterion(1, "size_bound")
	row.Code = strings.Repeat("a", harness.MaxProofsList)
	r := newGateRig(t, gateRigCriteria(testCriterion("size_bound")), row)
	_, err := r.gate()
	var app *temporal.ApplicationError
	if !errors.As(err, &app) || !app.NonRetryable() || !strings.Contains(err.Error(), "the proofs list is ") || !strings.Contains(err.Error(), " bytes, past the 4 MiB the worker takes") {
		t.Fatalf("err = %v, want the terminal refusal naming the size", err)
	}
	if len(r.cluster.created()) != 0 || len(r.worker.lists) != 0 {
		t.Fatalf("pods %v, posts %d; want none", r.cluster.created(), len(r.worker.lists))
	}
}

// g5kernel stands in for the nodes' kernel logs: each kill it holds is of the pod asked for, at the time of the asking.
type g5kernel struct{ kills []kube.KernelKill }

func (k g5kernel) KernelLines(_ context.Context, _, _ time.Time, uid string) ([]kube.KernelKill, error) {
	var out []kube.KernelKill
	for _, kill := range k.kills {
		kill.PodUID, kill.At = uid, time.Now()
		out = append(out, kill)
	}
	return out, nil
}

// g5endPodOnNode is g5endPodAfterItsList for a pod that ran on node.
func (g *gateRig) g5endPodOnNode(node string) {
	go func() {
		for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			g.worker.mu.Lock()
			handed := len(g.worker.lists) > 0
			g.worker.mu.Unlock()
			if pods := g.cluster.created(); handed && len(pods) > 0 {
				path := "/api/v1/namespaces/factory-agents-" + g.task + "/pods/" + pods[0]
				g.cluster.mu.Lock()
				labels := g.cluster.labels[path]
				g.cluster.mu.Unlock()
				g.cluster.api.Put(path, `{"metadata":{"name":"`+pods[0]+`","labels":`+labels+`},"spec":{"nodeName":"`+node+`"},`+
					`"status":{"phase":"Failed","podIP":"127.0.0.1","startTime":"`+time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)+`"}}`)
				return
			}
		}
	}()
}
