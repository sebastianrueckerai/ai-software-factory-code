package proofs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

const imageNotFound = `rpc error: code = NotFound desc = failed to pull and unpack image "reg/worker@sha256:abc": failed to resolve reference "reg/worker@sha256:abc": reg/worker@sha256:abc: not found`

const sizeBoundCode = "package size_bound\n\nfunc TestSizeBound(t *testing.T) {}\n"

// atMainWide is the plan whose feature card sizes cites all_green,
// size_bound, group_open (no row) and size_bound again.
func atMainWide() factoryd.Plan {
	p := atMainPlan()
	item := func(id string) factoryd.PlanItem { return factoryd.PlanItem{Criterion: id, Text: "the item of " + id} }
	p.Cards[1].Acceptance = []factoryd.PlanItem{item("all_green"), item("size_bound"), item("group_open"), item("size_bound")}
	return p
}

// atMainCites is the plan whose card sizes cites the criteria ids.
func atMainCites(ids ...string) factoryd.Plan {
	p := atMainPlan()
	p.Cards[1].Acceptance = nil
	for _, id := range ids {
		p.Cards[1].Acceptance = append(p.Cards[1].Acceptance, factoryd.PlanItem{Criterion: id, Text: "the item of " + id})
	}
	return p
}

// atMainHoldout is a stored hold-out row.
func atMainHoldout() factoryd.PlanProof {
	return factoryd.PlanProof{Idx: 3, Origin: factoryd.ProofOriginHoldout, ID: "key_log", Claim: "Every key turn lands in the log", Inputs: "three turns of key 7",
		Expected: "three log rows", State: factoryd.ProofStored, Suite: "proofs/key_log", Name: "TestKeyLog", Path: "proofs/key_log/key_log_test.go", Code: "package key_log"}
}

// planOf is the plan task of rig r: the rigs of a package share one
// database, so each files its own.
func planOf(r *rig) string { return "plan-" + r.task }

// seedPlanOf files plan p with its rows under the plan task of r.
func (r *rig) seedPlanOf(p factoryd.Plan, rows ...factoryd.PlanProof) {
	r.t.Helper()
	ctx := context.Background()
	id := planOf(r)
	if err := r.pg.CreateTask(ctx, kernel.Task{ID: id, Kind: "agent", Track: policy.TrackPlan, Status: "running", Repository: r.repo}); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.pg.AddPlanRevision(ctx, id, mustMarshal(p), "sha1"); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.pg.PutPlanProofs(ctx, id, 1, rows); err != nil {
		r.t.Fatal(err)
	}
}

// cardOf creates the card of key under the plan of r as task id.
func (r *rig) cardOf(id, key, source string) {
	r.t.Helper()
	if err := r.pg.CreateTask(context.Background(), kernel.Task{ID: id, Kind: "agent", Track: "direct", Status: "running", Repository: r.repo,
		Source: source, Parent: planOf(r), PlanKey: key, Objective: "card", BudgetEUR: 5}); err != nil {
		r.t.Fatal(err)
	}
}

// atMain is a rig with plan p and rows, and the card c-<task> of key key.
func atMain(t *testing.T, key string, p factoryd.Plan, rows ...factoryd.PlanProof) *rig {
	t.Helper()
	r := newRig(t, false)
	r.seedPlanOf(p, append(rows, atMainHoldout())...)
	r.cardOf("c-"+r.task, key, factoryd.SourcePlan)
	return r
}

// atMainRun runs the activity on the card of the rig.
func (r *rig) atMainRun(t *testing.T, id string) (factoryd.ProofsAtMain, error) {
	t.Helper()
	val, err := r.activity(context.Background(), factoryd.ActivityProofsAtMain, id)
	var got factoryd.ProofsAtMain
	if err == nil {
		err = val.Get(&got)
	}
	return got, err
}

// atMainStep is the line of step on the timeline of task id, nil when
// there is none.
func (r *rig) atMainStep(t *testing.T, id, step string) map[string]any {
	t.Helper()
	body, err := r.objects.Get(context.Background(), "sessions/"+id+"/timeline.jsonl")
	if err != nil {
		return nil
	}
	var last map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(body), []byte("\n")) {
		var m map[string]any
		if json.Unmarshal(line, &m) == nil && m["step"] == step {
			last = m
		}
	}
	return last
}

// posted are the lists the proofs pod was handed.
func (r *rig) posted() []string {
	r.worker.mu.Lock()
	defer r.worker.mu.Unlock()
	return slices.Clone(r.worker.lists)
}

// idle: the run made no pod, no list and no line.
func (r *rig) idle(t *testing.T, id string) {
	t.Helper()
	if n := len(r.cluster.created()); n != 0 || len(r.posted()) != 0 || r.atMainStep(t, id, "proofs_at_main") != nil {
		t.Fatalf("pods %d, lists %q, line %v; want none", n, r.posted(), r.atMainStep(t, id, "proofs_at_main"))
	}
}

// untouched: the run left every row stored, recorded no event and wrote
// no verdict row on the card.
func (r *rig) untouched(t *testing.T, id string) {
	t.Helper()
	ctx := context.Background()
	rows, err := r.pg.PlanProofs(ctx, planOf(r))
	if err != nil {
		t.Fatal(err)
	}
	for _, pp := range rows {
		if pp.State != factoryd.ProofStored {
			t.Fatalf("row %d is %s, want every row still stored", pp.Idx, pp.State)
		}
	}
	for _, task := range []string{id, planOf(r)} {
		if events, err := r.pg.TaskEvents(ctx, task, 50); err != nil || len(events) != 0 {
			t.Fatalf("events of %s = %+v, %v; want none", task, events, err)
		}
	}
	if v, err := r.pg.CriteriaVerdicts(ctx, id); err != nil || len(v) != 0 {
		t.Fatalf("verdict rows = %+v, %v; want none", v, err)
	}
}

// list is the one list the proofs pod was handed.
func (r *rig) list(t *testing.T) []harness.Proof {
	t.Helper()
	var list []harness.Proof
	if len(r.posted()) != 1 || json.Unmarshal([]byte(r.posted()[0]), &list) != nil {
		t.Fatalf("posted lists = %q, want one", r.posted())
	}
	return list
}

func (r *rig) mainHead() string { return r.fj.Branch(r.repo, "main") }

func (r *rig) criteriaLine(t *testing.T, id string) string {
	t.Helper()
	step := r.atMainStep(t, id, "proofs_at_main")
	if step == nil {
		t.Fatal("no proofs_at_main line")
	}
	b, _ := json.Marshal(step["criteria"])
	return string(b)
}

func wantMet(r *rig, ids string) factoryd.ProofsAtMain {
	return factoryd.ProofsAtMain{Head: r.mainHead(), Met: true, Reason: "proofs met at " + textutil.ShortSHA(r.mainHead()) + ": " + ids}
}

func wantFinding(r *rig, text string) factoryd.ProofsAtMain {
	return factoryd.ProofsAtMain{Head: r.mainHead(), Findings: []string{text + textutil.ShortSHA(r.mainHead())}}
}

func TestProofsAtMainRunsTheCitedCriteriaAtMainsHeadAlone(t *testing.T) {
	r := atMain(t, "sizes", atMainCites("all_green", "size_bound"), atMainRows()...)
	r.cluster.script(runs(proofLines(passedRun(t, "size_bound", "TestSizeBound"))))
	id := "c-" + r.task
	got, err := r.atMainRun(t, id)
	if err != nil {
		t.Fatal(err)
	}
	if want := wantMet(r, "size_bound"); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	pods := r.cluster.created()
	if len(pods) != 1 {
		t.Fatalf("pods = %v, want one", pods)
	}
	var fetch map[string]string
	for _, c := range r.cluster.podSpec(pods[0])["initContainers"].([]any) {
		if c := c.(map[string]any); c["name"] == "fetch" {
			fetch = map[string]string{}
			for _, e := range c["env"].([]any) {
				e := e.(map[string]any)
				fetch[e["name"].(string)], _ = e["value"].(string)
			}
		}
	}
	if head := r.mainHead(); fetch["PR_REF"] != head || fetch["REPO_SHA"] != head {
		t.Fatalf("fetch env = %v, want main's head %s fetched by itself", fetch, head)
	}
	want := []harness.Proof{{ID: "size_bound", Suite: "./proofs/size_bound", Name: "TestSizeBound",
		File: &harness.ProofFile{Path: "proofs/size_bound/size_bound_test.go", Content: "package size_bound"}}}
	if list := r.list(t); !reflect.DeepEqual(list, want) {
		t.Fatalf("list = %+v, want %+v", list, want)
	}
	step := r.atMainStep(t, id, "proofs_at_main")
	if g := r.criteriaLine(t, id); step["head"] != r.mainHead() || g != `[{"id":"size_bound","outcome":"passed"}]` {
		t.Fatalf("line = %v", step)
	}
	r.untouched(t, id)
}

func TestProofsAtMainNamesOnlyTheCriteriaNotMet(t *testing.T) {
	failed := failedRun(t, "size_bound", "TestSizeBound", "--- FAIL: TestSizeBound (0.00s)&#xA;    want 400, got 404")
	failed.Output = "=== RUN   TestSizeBound\n--- FAIL: TestSizeBound (0.00s)\n    want 400, got 404\nFAIL"
	t.Run("two not met", func(t *testing.T) {
		r := atMain(t, "sizes", atMainWide(), atMainRows()...)
		r.cluster.script(runs(proofLines(failed)))
		id := "c-" + r.task
		got, err := r.atMainRun(t, id)
		if err != nil {
			t.Fatal(err)
		}
		if want := wantFinding(r, "the proofs of size_bound and group_open are not met at main "); !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
		if g := r.criteriaLine(t, id); g != `[{"id":"size_bound","outcome":"failed"},{"id":"group_open","outcome":"no proof"}]` {
			t.Fatalf("line criteria = %s", g)
		}
		for _, surface := range []string{string(mustMarshal(got)), string(mustMarshal(r.atMainStep(t, id, "proofs_at_main")))} {
			for _, leak := range []string{"want 400", "TestSizeBound", "package", "proofs/size_bound", "key_log"} {
				if strings.Contains(surface, leak) {
					t.Fatalf("%s carries %q", surface, leak)
				}
			}
		}
		r.untouched(t, id)
	})
	t.Run("one not met", func(t *testing.T) {
		r := atMain(t, "sizes", atMainCites("all_green", "size_bound"), atMainRows()...)
		r.cluster.script(runs(proofLines(failed)))
		got, err := r.atMainRun(t, "c-"+r.task)
		if want := wantFinding(r, "the proof of size_bound is not met at main "); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, %v, want %+v", got, err, want)
		}
		r.untouched(t, "c-"+r.task)
	})
	t.Run("flagged", func(t *testing.T) {
		rows := atMainRows()
		rows[0].Flag = factoryd.ProofFlagUnrunnable
		r := atMain(t, "sizes", atMainCites("all_green", "size_bound"), rows...)
		id := "c-" + r.task
		got, err := r.atMainRun(t, id)
		if want := wantFinding(r, "the proof of size_bound is not met at main "); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, %v, want %+v", got, err, want)
		}
		if n := len(r.cluster.created()); n != 0 {
			t.Fatalf("pods = %d, want none: the flagged proof makes no run", n)
		}
		if g := r.criteriaLine(t, id); g != `[{"id":"size_bound","outcome":"flagged"}]` {
			t.Fatalf("line criteria = %s", g)
		}
		r.untouched(t, id)
	})
}

func mustMarshal(v any) []byte {
	b, _ := json.Marshal(v)
	return b
}

func TestProofsAtMainOfACardThatCitesNothing(t *testing.T) {
	for name, key := range map[string]string{"the foundation card": "base", "the integration card": "integ", "an invariant alone": "sizes"} {
		t.Run(name, func(t *testing.T) {
			p := atMainPlan()
			if key == "sizes" {
				p = atMainCites("all_green")
			}
			r := atMain(t, key, p, atMainRows()...)
			r.cluster.script(runs(proofLines(passedRun(t, "all_green", "TestA"))))
			id := "c-" + r.task
			if got, err := r.atMainRun(t, id); err != nil || !reflect.DeepEqual(got, factoryd.ProofsAtMain{}) {
				t.Fatalf("got %+v, %v; want none", got, err)
			}
			r.idle(t, id)
		})
	}
	t.Run("no plan filed", func(t *testing.T) {
		r := atMain(t, "base", atMainPlan(), atMainRows()...)
		if got, err := r.atMainRun(t, r.task); err != nil || !reflect.DeepEqual(got, factoryd.ProofsAtMain{}) {
			t.Fatalf("got %+v, %v; want none", got, err)
		}
		r.idle(t, r.task)
	})
	t.Run("a task that is gone", func(t *testing.T) {
		r := atMain(t, "base", atMainPlan(), atMainRows()...)
		if got, err := r.atMainRun(t, "no-such-task"); err == nil || !reflect.DeepEqual(got, factoryd.ProofsAtMain{}) {
			t.Fatalf("got %+v, %v; want an error", got, err)
		}
	})
}

func TestProofsAtMainOfAPlanCardsSuccessor(t *testing.T) {
	r := newRig(t, false)
	r.seedPlanOf(atMainPlan(), atMainRows()...)
	id := "succ-" + r.task
	r.cardOf(id, "doors", factoryd.SourceSuccessor)
	r.cluster.script(runs(proofLines(passedRun(t, "door", "TestDoor"))))
	if got, err := r.atMainRun(t, id); err != nil || !reflect.DeepEqual(got, wantMet(r, "door")) {
		t.Fatalf("got %+v, %v, want %+v", got, err, wantMet(r, "door"))
	}
}

func TestProofsAtMainOfADeltaCard(t *testing.T) {
	r := atMain(t, "delta1", atMainPlan(), atMainRows()...)
	var tl []byte
	for _, line := range []map[string]any{
		{"step": "delta_card", "key": "delta1", "criteria": []string{"door"}},
		{"step": "delta_card", "key": "delta1", "criteria": []string{"size_bound"}},
		{"step": "delta_card", "key": "delta2", "criteria": []string{"group_open"}},
		{"step": "other"},
	} {
		tl = append(tl, mustMarshal(line)...)
		tl = append(tl, '\n')
	}
	if err := r.objects.Put(context.Background(), "sessions/"+planOf(r)+"/timeline.jsonl", tl); err != nil {
		t.Fatal(err)
	}
	r.cluster.script(runs(proofLines(passedRun(t, "size_bound", "TestSizeBound"))))
	id := "c-" + r.task
	if got, err := r.atMainRun(t, id); err != nil || !reflect.DeepEqual(got, wantMet(r, "size_bound")) {
		t.Fatalf("got %+v, %v, want %+v", got, err, wantMet(r, "size_bound"))
	}
	if list := r.list(t); len(list) != 1 || list[0].ID != "size_bound" {
		t.Fatalf("list = %+v, want size_bound's proof alone", list)
	}
	r.untouched(t, id)
}

func TestProofsAtMainOfADeltaCardTheTimelineNamesNoKey(t *testing.T) {
	for name, timeline := range map[string]string{"no timeline": "", "a line that is no json": "not json\n"} {
		t.Run(name, func(t *testing.T) {
			r := atMain(t, "delta1", atMainPlan(), atMainRows()...)
			if timeline != "" {
				if err := r.objects.Put(context.Background(), "sessions/"+planOf(r)+"/timeline.jsonl", []byte(timeline)); err != nil {
					t.Fatal(err)
				}
			}
			id := "c-" + r.task
			if got, err := r.atMainRun(t, id); err != nil || !reflect.DeepEqual(got, factoryd.ProofsAtMain{}) {
				t.Fatalf("got %+v, %v; want none", got, err)
			}
			r.idle(t, id)
		})
	}
}

func TestProofsAtMainWhereTheProofsCannotStart(t *testing.T) {
	t.Run("a pod that never starts", func(t *testing.T) {
		r := atMain(t, "sizes", atMainWide(), atMainRows()...)
		pull := map[string]any{"phase": "Pending", "initContainerStatuses": []any{map[string]any{"name": "fetch",
			"state": map[string]any{"waiting": map[string]any{"reason": "ErrImagePull", "message": imageNotFound}}}}}
		r.cluster.script(podScript{status: string(mustMarshal(pull))})
		id := "c-" + r.task
		if got, err := r.atMainRun(t, id); err != nil || !reflect.DeepEqual(got, factoryd.ProofsAtMain{}) {
			t.Fatalf("got %+v, %v; want none and no error", got, err)
		}
		step := r.atMainStep(t, id, "proofs_at_main")
		if failed, _ := step["start_failed"].(string); step["head"] != r.mainHead() || !strings.HasPrefix(failed, "start failed: image pull: ") || step["criteria"] != nil {
			t.Fatalf("line = %v, want main's head and the start failure", step)
		}
		r.untouched(t, id)
	})
	t.Run("a worker that ran no entry", func(t *testing.T) {
		r := atMain(t, "sizes", atMainWide(), atMainRows()...)
		closing, _ := json.Marshal(harness.WorkerEnvelope{Type: "proofs", Proofs: &harness.Proofs{Error: "proofs mode: the fetch failed"}})
		r.cluster.script(runs(string(closing) + "\n"))
		id := "c-" + r.task
		if got, err := r.atMainRun(t, id); err != nil || !reflect.DeepEqual(got, factoryd.ProofsAtMain{}) {
			t.Fatalf("got %+v, %v; want none and no error", got, err)
		}
		if step := r.atMainStep(t, id, "proofs_at_main"); step["start_failed"] != "start failed: proofs mode: the fetch failed" || step["criteria"] != nil {
			t.Fatalf("line = %v, want the start failure", step)
		}
		r.untouched(t, id)
	})
}

func TestProofsAtMainThatEndsEarly(t *testing.T) {
	r := atMain(t, "sizes", atMainCites("size_bound", "door"), atMainRows()...)
	ended := proofLines(passedRun(t, "size_bound", "TestSizeBound"))
	id := "c-" + r.task
	r.cluster.script(runs(ended[:strings.LastIndex(ended[:len(ended)-1], "\n")+1]))
	go func() {
		await(t, "the list", func() bool { return len(r.posted()) == 1 })
		for _, pod := range r.cluster.created() {
			r.cluster.api.Put("/api/v1/namespaces/factory-agents-"+id+"/pods/"+pod, `{"metadata":{"name":"`+pod+`"},"status":{"phase":"Failed"}}`)
		}
	}()
	got, err := r.atMainRun(t, id)
	if want := wantFinding(r, "the proof of door is not met at main "); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v, want %+v", got, err, want)
	}
	if g := r.criteriaLine(t, id); g != `[{"id":"size_bound","outcome":"passed"},{"id":"door","outcome":"no report"}]` {
		t.Fatalf("line criteria = %s", g)
	}
	r.untouched(t, id)
}

// branchOf is the card's branch on the bot's fork of the repository, made
// from sha when sha is not "", else one commit past main's head.
func (r *rig) branchOf(t *testing.T, id, sha string) string {
	t.Helper()
	repo, _ := kernel.SplitRepo(r.repo)
	if err := r.f.EnsureFork(context.Background(), repo); err != nil {
		t.Fatal(err)
	}
	fork := r.f.Fork(repo)
	full := fork.Owner + "/" + fork.Name
	if sha != "" {
		r.fj.SetBranch(full, "factory/"+id, sha)
		return full
	}
	r.fj.Commit(full, "factory/"+id, "the card's work", map[string]string{"work.go": "package work\n"})
	return full
}

func TestProofsAtMainLeavesABranchAheadOfMain(t *testing.T) {
	r := atMain(t, "doors", atMainPlan(), atMainRows()...)
	id := "c-" + r.task
	r.branchOf(t, id, "")
	r.cluster.script(runs(proofLines(passedRun(t, "door", "TestDoor"))))
	if got, err := r.atMainRun(t, id); err != nil || !reflect.DeepEqual(got, factoryd.ProofsAtMain{}) {
		t.Fatalf("got %+v, %v; want none", got, err)
	}
	r.idle(t, id)
}

func TestProofsAtMainTakesABranchMainHolds(t *testing.T) {
	r := atMain(t, "doors", atMainPlan(), atMainRows()...)
	id := "c-" + r.task
	r.branchOf(t, id, r.mainHead())
	r.cluster.script(runs(proofLines(passedRun(t, "door", "TestDoor"))))
	if got, err := r.atMainRun(t, id); err != nil || !reflect.DeepEqual(got, wantMet(r, "door")) {
		t.Fatalf("got %+v, %v, want %+v", got, err, wantMet(r, "door"))
	}
}

func TestProofsAtMainFailsClosedOnAnUnreadBranch(t *testing.T) {
	r := atMain(t, "doors", atMainPlan(), atMainRows()...)
	id := "c-" + r.task
	repo, _ := kernel.SplitRepo(r.repo)
	fork := r.f.Fork(repo)
	full := fork.Owner + "/" + fork.Name
	r.fj.AddRepo(full, map[string]string{"other.txt": "unrelated history\n"})
	r.fj.Grant(full, r.fj.BotUser, "write")
	r.fj.Commit(full, "factory/"+id, "unrelated work", map[string]string{"work.go": "package work\n"})
	r.cluster.script(runs(proofLines(passedRun(t, "door", "TestDoor"))))
	if got, err := r.atMainRun(t, id); err == nil || !reflect.DeepEqual(got, factoryd.ProofsAtMain{}) {
		t.Fatalf("got %+v, %v; want not met and the failed read", got, err)
	}
	r.idle(t, id)
}
