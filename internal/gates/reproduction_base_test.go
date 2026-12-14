package gates_test

import (
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func TestASignalCardReproducesAtTheBaseItsFilingPinned(t *testing.T) {
	r, c := g8podRig(t, func(tk *kernel.Task) { tk.Source, tk.ReproBase = factoryd.SourceAlert, "roll-7" })
	c.script(g8reports(2, "panic: runtime error: invalid memory address"), g8reports(0, "ok"))
	res, err := run[factoryd.ReproResult](t, r, factoryd.ActivityGateReproduction, r.task, r.pr, r.head)
	if err != nil {
		t.Fatal(err)
	}
	if res.BaseExit != 2 || res.Exit != 0 || res.InTest || !res.Reproduced() {
		t.Fatalf("result = %+v, want the bug shown at the pinned base and the fix at the head", res)
	}
	if c.created() != 2 || !strings.Contains(c.spec(0), `{"name":"CHECKOUT_SHA","value":"roll-7"}`) {
		t.Fatalf("pods %d; the base pod does not run at the pinned tree: %s", c.created(), c.spec(0))
	}
	if got := r.comments(); len(got) != 1 || !strings.Contains(got[0], "reproduced at base (exit 2 at roll-7)") {
		t.Fatalf("comments = %q", got)
	}
}

func TestAGuardClassCardReproducesInTestWithoutABasePod(t *testing.T) {
	cmd := "cat > unwired_test.go <<'EOF'\npackage factoryd\nEOF\ngo test ./internal/factoryd -run TestReproUnwiredIntake"
	r, c := g8podRig(t, func(tk *kernel.Task) {
		tk.Source, tk.ReproBase, tk.ReproCommand = factoryd.SourceAlert, "roll-7", ""
	})
	// a session files the reproduction, never the filing of the card
	if err := r.pg.SetAgentRepro(t.Context(), r.task, answers.ReproAnswer{Command: cmd, InTest: true}); err != nil {
		t.Fatal(err)
	}
	c.script(g8reports(0, "ok: the unwired delivery answers 500 with a body"))
	res, err := run[factoryd.ReproResult](t, r, factoryd.ActivityGateReproduction, r.task, r.pr, r.head)
	if err != nil {
		t.Fatal(err)
	}
	want := factoryd.ReproResult{Ran: true, Command: cmd, Output: "ok: the unwired delivery answers 500 with a body", ByAgent: true, InTest: true}
	if res != want {
		t.Fatalf("result = %+v, want %+v", res, want)
	}
	if !res.Reproduced() || !res.Passed() {
		t.Fatalf("the in-test pair must prove the fix: %+v", res)
	}
	if c.created() != 1 || !strings.Contains(c.spec(0), `{"name":"REPO_SHA","value":"`+r.head+`"}`) || strings.Contains(c.spec(0), "CHECKOUT_SHA") {
		t.Fatalf("pods %d; the one pod must run at the head: %s", c.created(), c.spec(0))
	}
	cm := r.comments()
	if len(cm) != 1 {
		t.Fatalf("comments = %q", cm)
	}
	for _, w := range []string{"**reproduced in test**", "the base is the head", "the command is the agent's own reproduction"} {
		if !strings.Contains(cm[0], w) {
			t.Errorf("comment lacks %q: %s", w, cm[0])
		}
	}
	if strings.Contains(cm[0], "Output tail at the base") {
		t.Errorf("an in-test run has no base tail: %s", cm[0])
	}
	if step := r.timelineStep("gate_reproduction"); step["in_test"] != true || step["base"] != r.head {
		t.Fatalf("timeline step = %v, want in_test at base %s", step, r.head)
	}
	yes := true
	ok, _, unmet := factoryd.AutoMerge(factoryd.GateResults{Policy: factoryd.PolicyGate{Class: policy.ClassNormal, Outcome: policy.OutcomeAuto, MergeRule: policy.MergeAuto},
		ChecksPassed: true, Reproduction: res}, factoryd.Review{Verdict: "approve", Summary: "a narrow guard", StrictImprovement: &yes}, "api")
	if !ok {
		t.Fatalf("auto merge unmet: %v", unmet)
	}
}

func TestAnOrdinaryCardShowsTheBugAtItsStampedBase(t *testing.T) {
	r, c := g8podRig(t, nil)
	r.fj.Commit(repoFull, "main", "main moves on", map[string]string{"later.txt": "x\n"})
	c.script(g8reports(1, "FAIL: TestY"), g8reports(0, "ok"))
	res, err := run[factoryd.ReproResult](t, r, factoryd.ActivityGateReproduction, r.task, r.pr, r.head)
	if err != nil {
		t.Fatal(err)
	}
	if res.BaseExit != 1 || res.Exit != 0 || !res.Reproduced() || res.InTest {
		t.Fatalf("result = %+v", res)
	}
	if !strings.Contains(c.spec(0), `{"name":"CHECKOUT_SHA","value":"`+r.base+`"}`) {
		t.Fatalf("the base pod does not run at the task's stamp %s: %s", r.base, c.spec(0))
	}
}
