package proofs_test

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// atMainWide is the plan whose feature card sizes cites all_green,
// size_bound, group_open (no row) and size_bound again.
func atMainWide() plans.Plan {
	p := atMainPlan()
	item := func(id string) plans.PlanItem { return plans.PlanItem{Criterion: id, Text: "the item of " + id} }
	p.Cards[1].Acceptance = []plans.PlanItem{item("all_green"), item("size_bound"), item("group_open"), item("size_bound")}
	return p
}

// atMainCites is the plan whose card sizes cites the criteria ids.
func atMainCites(ids ...string) plans.Plan {
	p := atMainPlan()
	p.Cards[1].Acceptance = nil
	for _, id := range ids {
		p.Cards[1].Acceptance = append(p.Cards[1].Acceptance, plans.PlanItem{Criterion: id, Text: "the item of " + id})
	}
	return p
}

// atMainHoldout is a stored hold-out row.
func atMainHoldout() gateresults.PlanProof {
	return gateresults.PlanProof{Idx: 3, Origin: gateresults.ProofOriginHoldout, ID: "key_log", Claim: "Every key turn lands in the log", Inputs: "three turns of key 7",
		Expected: "three log rows", State: gateresults.ProofStored, Suite: "proofs/key_log", Name: "TestKeyLog", Path: "proofs/key_log/key_log_test.go", Code: "package key_log"}
}

// atMain is a rig with plan p and rows, and the card c-<task> of key key.
func atMain(t *testing.T, key string, p plans.Plan, rows ...gateresults.PlanProof) *rig {
	t.Helper()
	r := newRig(t, false)
	r.seedPlan(p, "running", append(rows, atMainHoldout())...)
	r.cardOf("c-"+r.task, key, "running")
	return r
}

// atMainRun runs the activity on the card of the rig.
func (r *rig) atMainRun(t *testing.T, id string) (gateresults.ProofsAtMain, error) {
	t.Helper()
	val, err := r.activity(context.Background(), stepnames.ActivityProofsAtMain, id)
	var got gateresults.ProofsAtMain
	if err == nil {
		err = val.Get(&got)
	}
	return got, err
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
	if n := len(r.cluster.created()); n != 0 || len(r.posted()) != 0 || r.step(id, "proofs_at_main") != nil {
		t.Fatalf("pods %d, lists %q, line %v; want none", n, r.posted(), r.step(id, "proofs_at_main"))
	}
}

// untouched: the run left every row stored, recorded no event and wrote
// no verdict row on the card.
func (r *rig) untouched(t *testing.T, id string) {
	t.Helper()
	ctx := context.Background()
	rows, err := r.pg.PlanProofs(ctx, r.plan())
	if err != nil {
		t.Fatal(err)
	}
	for _, pp := range rows {
		if pp.State != gateresults.ProofStored {
			t.Fatalf("row %d is %s, want every row still stored", pp.Idx, pp.State)
		}
	}
	for _, task := range []string{id, r.plan()} {
		if events, err := r.pg.TaskEvents(ctx, task, 50); err != nil || len(events) != 0 {
			t.Fatalf("events of %s = %+v, %v; want none", task, events, err)
		}
	}
	if v, err := r.pg.CriteriaVerdicts(ctx, id); err != nil || len(v) != 0 {
		t.Fatalf("verdict rows = %+v, %v; want none", v, err)
	}
}

func (r *rig) mainHead() string { return r.fj.Branch(r.repo, "main") }

func (r *rig) criteriaLine(t *testing.T, id string) string {
	t.Helper()
	step := r.step(id, "proofs_at_main")
	if step == nil {
		t.Fatal("no proofs_at_main line")
	}
	b, _ := json.Marshal(step["criteria"])
	return string(b)
}

func wantFinding(r *rig, text string) gateresults.ProofsAtMain {
	return gateresults.ProofsAtMain{Head: r.mainHead(), Findings: []string{text + textutil.ShortSHA(r.mainHead())}}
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
		for _, surface := range []string{string(mustMarshal(got)), string(mustMarshal(r.step(id, "proofs_at_main")))} {
			for _, leak := range []string{"want 400", "TestSizeBound", "package", "proofs/size_bound", "key_log"} {
				if strings.Contains(surface, leak) {
					t.Fatalf("%s carries %q", surface, leak)
				}
			}
		}
		r.untouched(t, id)
	})
	t.Run("a human criterion has no proof to run", func(t *testing.T) {
		p := atMainCites("size_bound", "pages_ok")
		p.Criteria = append(p.Criteria, plans.PlanCriterion{ID: "pages_ok", Kind: plans.CriterionHuman, Claim: "pages look right", Evidence: "a screenshot of each page"})
		r := atMain(t, "sizes", p, atMainRows()...)
		r.cluster.script(runs(proofLines(passedRun(t, "size_bound", "TestSizeBound"))))
		id := "c-" + r.task
		got, err := r.atMainRun(t, id)
		if want := wantFinding(r, "the proof of pages_ok is not met at main "); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, %v, want %+v", got, err, want)
		}
		if g := r.criteriaLine(t, id); g != `[{"id":"size_bound","outcome":"passed"},{"id":"pages_ok","outcome":"no proof"}]` {
			t.Fatalf("line criteria = %s", g)
		}
		r.untouched(t, id)
	})
	t.Run("judged broken", func(t *testing.T) {
		r := atMain(t, "sizes", atMainCites("all_green", "size_bound"), atMainRows()...)
		if err := r.pg.JudgePlanProofs(context.Background(), r.plan(), []gateresults.PlanProof{{Idx: 1, Judgment: gateresults.JudgmentCannotPass,
			Blocker: gateresults.BlockerBrokenTest, JudgmentReason: "it asserts nothing", Recommendation: "assert the 400"}}); err != nil {
			t.Fatal(err)
		}
		id := "c-" + r.task
		got, err := r.atMainRun(t, id)
		if want := wantFinding(r, "the proof of size_bound is not met at main "); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, %v, want %+v", got, err, want)
		}
		if n := len(r.cluster.created()); n != 0 {
			t.Fatalf("pods = %d, want none: the broken proof makes no run", n)
		}
		if g := r.criteriaLine(t, id); g != `[{"id":"size_bound","outcome":"broken"}]` {
			t.Fatalf("line criteria = %s", g)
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
	if got, err := r.atMainRun(t, id); err == nil || !reflect.DeepEqual(got, gateresults.ProofsAtMain{}) {
		t.Fatalf("got %+v, %v; want not met and the failed read", got, err)
	}
	r.idle(t, id)
}

// A red main proves nothing about the card's work: no proof runs, and the
// answer says what the card waits for.
func TestProofsAtMainWaitWhileMainIsRed(t *testing.T) {
	r := atMain(t, "sizes", atMainCites("size_bound"), atMainRows()...)
	r.cluster.script(runs(proofLines(passedRun(t, "size_bound", "TestSizeBound"))))
	id := "c-" + r.task
	if ok, err := r.pg.PauseQueue(t.Context(), cases.QueuePause{Project: r.repo, RunID: 7, SHA: "bad", Since: time.Now()}); err != nil || !ok {
		t.Fatalf("pause = %v, %v", ok, err)
	}
	got, err := r.atMainRun(t, id)
	if want := (gateresults.ProofsAtMain{Waits: "waits on main, which is red: its failed jobs run again"}); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v, want %+v", got, err, want)
	}
	r.idle(t, id)
}
