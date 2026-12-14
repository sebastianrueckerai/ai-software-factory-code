package gates_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// g5proofsOf is the line's proofs of the gate_criteria step as maps.
func (g *gateRig) g5proofsOf() []map[string]any {
	g.t.Helper()
	var out []map[string]any
	for _, p := range g.timelineStep("gate_criteria")["proofs"].([]any) {
		out = append(out, p.(map[string]any))
	}
	return out
}

// g5endPodAfterItsList fails the first proofs pod once the worker has its list: the platform ended it.
func (g *gateRig) g5endPodAfterItsList() {
	go func() {
		for end := time.Now().Add(time.Minute); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
			g.worker.mu.Lock()
			handed := len(g.worker.lists) > 0
			g.worker.mu.Unlock()
			if pods := g.cluster.created(); handed && len(pods) > 0 {
				g.cluster.api.Put("/api/v1/namespaces/factory-agents-"+g.task+"/pods/"+pods[0], `{"metadata":{"name":"`+pods[0]+`"},"status":{"phase":"Failed","podIP":"127.0.0.1"}}`)
				return
			}
		}
	}()
}

func TestAnOpenProofRunsFromTheTreeAtTheHead(t *testing.T) {
	const absent = "criterion group_open: its open proof is not at acceptance/group_open_test.go in "
	plan := gateRigCriteria(g5BlindPlan().Criteria[1])
	rows := g5BlindRows()[1:2]

	t.Run("a path with no file there makes no run and the finding names the path", func(t *testing.T) {
		r := newGateRig(t, plan, rows...)
		res, err := r.gate()
		line := absent + r.head[:7]
		want := line + ": commit the test below there.\nTestGroupOpen in ./acceptance:\n```\npackage acceptance // group_open v1\n```"
		if err != nil || !slices.Equal(res.Findings, []string{want}) || len(r.cluster.created()) != 0 {
			t.Fatalf("result = %+v, %v, pods %v; want no pod and the finding\n%s", res, err, r.cluster.created(), want)
		}
		if c := r.comments(); len(c) != 1 || !strings.Contains(c[0], "0 of 1 criteria met") || !strings.Contains(c[0], line+"\n") || strings.Contains(c[0], "package acceptance") {
			t.Fatalf("comments = %q, want the line alone", c)
		}
		wantRow := factoryd.CriterionVerdict{Criterion: "group_open", Verdict: "unmet", Evidence: "open: " + line, Kind: factoryd.CriterionTest,
			Source: factoryd.CriteriaSourceGate, DecidedBy: kernel.FactoryDecider}
		if got := r.verdicts("t1"); !slices.Equal(got, []factoryd.CriterionVerdict{wantRow}) {
			t.Fatalf("rows = %+v, want %+v", got, wantRow)
		}
		if p := r.g5proofsOf(); len(p) != 1 || p[0]["state"] != "open" || p[0]["outcome"] != "" || p[0]["path"] != "acceptance/group_open_test.go" {
			t.Fatalf("the line's proofs = %v; want group_open open with no outcome", p)
		}
	})

	t.Run("a file there runs and a red run is a finding without an opening", func(t *testing.T) {
		r := newGateRig(t, plan, rows...)
		r.g5commit(map[string]string{"acceptance/group_open_test.go": "package acceptance // group_open v1"})
		r.cluster.script(proofsRuns(proofLog(harness.ProofRun{ID: "group_open", Exit: 1,
			Report: proofGzip(t, proofJunit(`<testcase name="TestGroupOpen"><failure message="Failed">--- FAIL: TestGroupOpen (0.00s)</failure></testcase>`))})))
		res, err := r.gate()
		if want := []string{"criterion group_open: TestGroupOpen in ./acceptance failed: Failed --- FAIL: TestGroupOpen (0.00s)"}; err != nil || !slices.Equal(res.Findings, want) {
			t.Fatalf("result = %+v, %v; want the findings %q", res, err, want)
		}
		if p := r.g5proofsOf(); len(p) != 1 || p[0]["changed"] != nil || p[0]["outcome"] != "failed" {
			t.Fatalf("the line's proofs = %v; want group_open failed, not changed", p)
		}
		if n := len(r.g5ProofOpened("t1")) + len(r.g5ProofOpened(gateRigPlan)); n != 0 {
			t.Fatalf("%d proof_opened events, want none", n)
		}
	})

	t.Run("a file past Forgejo's answer bound runs as changed", func(t *testing.T) {
		r := newGateRig(t, plan, rows...)
		r.g5commit(map[string]string{"acceptance/group_open_test.go": strings.Repeat("a", 1<<20+1)})
		r.cluster.script(proofsRuns(proofLog(passCriterion(t, "group_open", "TestGroupOpen"))))
		res, err := r.gate()
		if err != nil || len(res.Findings) != 0 || len(r.worker.lists) != 1 {
			t.Fatalf("result = %+v, %v, posts %d; want it run and met", res, err, len(r.worker.lists))
		}
		if p := r.g5proofsOf(); len(p) != 1 || p[0]["changed"] != true || p[0]["met"] != true {
			t.Fatalf("the line's proofs = %v; want group_open met and changed", p)
		}
	})
}

func TestAProofOpensOnceAndAStopBetweenTheEventAndTheRowRecordsNoSecondEvent(t *testing.T) {
	plan := gateRigCriteria(g5BlindPlan().Criteria[0])
	red := proofLog(harness.ProofRun{ID: "size_bound", Started: true, Exit: 1, Report: proofGzip(t, g5sizeBoundFail())})
	opened := func(r *gateRig) bool {
		rows := r.g5proofRows()
		return len(rows) == 1 && rows[0].State == factoryd.ProofOpened
	}

	t.Run("the next gate at the same head runs it from the tree", func(t *testing.T) {
		r := newGateRig(t, plan, g5BlindRows()[:1]...)
		r.cluster.script(proofsRuns(red))
		first, err := r.gate()
		if err != nil || len(first.Findings) != 1 || !strings.HasPrefix(first.Findings[0], "criterion size_bound: its blind proof ran red at "+r.head[:7]+".") {
			t.Fatalf("the first gate = %+v, %v; want size_bound open", first, err)
		}
		second, err := r.gate()
		want := "criterion size_bound: its open proof is not at proofs/size_bound/size_bound_test.go in " + r.head[:7] + ": commit the test below there.\n" +
			"TestSizeBound in ./proofs/size_bound:\n```\n" + g5sizeBoundCode + "```"
		if err != nil || !slices.Equal(second.Findings, []string{want}) || len(r.cluster.created()) != 1 {
			t.Fatalf("the second gate = %+v, %v, pods %v; want no pod and the finding\n%s", second, err, r.cluster.created(), want)
		}
		if !opened(r) || len(r.g5ProofOpened("t1")) != 1 || len(r.g5ProofOpened(gateRigPlan)) != 1 {
			t.Fatalf("rows %+v; want size_bound opened once", r.g5proofRows())
		}
	})

	t.Run("a stop between the event and the row runs the blind try again with no second event", func(t *testing.T) {
		r := newGateRig(t, plan, g5BlindRows()[:1]...)
		r.cluster.script(proofsRuns(red), proofsRuns(red))
		exec(t, r.pg, `CREATE OR REPLACE FUNCTION g5_fail_open() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'plan_proofs: connection reset'; END $$`)
		exec(t, r.pg, `CREATE TRIGGER g5_fail_open BEFORE UPDATE ON plan_proofs FOR EACH ROW EXECUTE FUNCTION g5_fail_open()`)
		t.Cleanup(func() {
			_, _ = r.pg.DB().ExecContext(context.Background(), `DROP TRIGGER IF EXISTS g5_fail_open ON plan_proofs`)
		})
		if _, err := r.gate(); err == nil || !strings.Contains(err.Error(), "plan_proofs: connection reset") {
			t.Fatalf("the first gate's err = %v, want the open's", err)
		}
		exec(t, r.pg, `DROP TRIGGER g5_fail_open ON plan_proofs`)
		res, err := r.gate()
		if err != nil || len(res.Findings) != 1 || !strings.HasPrefix(res.Findings[0], "criterion size_bound: its blind proof ran red at "+r.head[:7]+".") || len(r.cluster.created()) != 2 {
			t.Fatalf("the retry = %+v, %v, pods %v; want the blind try again", res, err, r.cluster.created())
		}
		if !opened(r) || len(r.g5ProofOpened("t1")) != 1 || len(r.g5ProofOpened(gateRigPlan)) != 1 {
			t.Fatalf("rows %+v; want size_bound opened, one event each", r.g5proofRows())
		}
	})
}

func TestABlindProofThePodNeverRanStaysStoredAndOpensNothing(t *testing.T) {
	plan := gateRigCriteria(factoryd.PlanCriterion{ID: "all_green", Kind: factoryd.CriterionInvariant, Suite: "./..."}, g5BlindPlan().Criteria[0])
	green := harness.ProofRun{ID: "all_green", Started: true, Report: proofGzip(t, proofJunit(`<testcase name="TestA"></testcase>`))}
	const outOfBudget = "proofs mode: the run's 35m0s ran out before this entry"
	unstarted := proofLog(green, harness.ProofRun{ID: "size_bound", Exit: -1, Output: outOfBudget},
		harness.ProofRun{ID: "holdout-4", Exit: -1, Output: "proofs mode: write proofs/key_log/key_log_test.go: no room"})
	for name, tc := range map[string]struct {
		body     string
		endEarly bool
		why      string
		rows     []factoryd.PlanProof
		holdouts string
	}{
		"a pod that ended early":           {proofLog(green), true, "the proofs pod ended early, before it reported this entry", g5BlindRows()[:1], `[]`},
		"entries the worker did not start": {unstarted, false, "check test wrote no report (exit -1): " + outOfBudget, []factoryd.PlanProof{g5BlindRows()[0], g5BlindRows()[3]}, `[{"id":"holdout-4","verdict":"unrunnable"}]`},
	} {
		t.Run(name, func(t *testing.T) {
			r := newGateRig(t, plan, tc.rows...)
			body := tc.body
			if tc.endEarly {
				body = body[:strings.LastIndex(strings.TrimSuffix(body, "\n"), "\n")+1]
				r.g5endPodAfterItsList()
			}
			r.cluster.script(proofsRuns(body))
			res, err := r.gate()
			line := "criterion size_bound: TestSizeBound in ./proofs/size_bound: " + tc.why
			if err != nil || !slices.Contains(res.Findings, line) {
				t.Fatalf("result = %+v, %v; want the finding %q", res, err, line)
			}
			rows := r.verdicts("t1")
			if i := slices.IndexFunc(rows, func(v factoryd.CriterionVerdict) bool { return v.Criterion == "size_bound" }); i < 0 || rows[i].Verdict != "unmet" || rows[i].Evidence != "blind: "+line {
				t.Fatalf("rows = %+v, want size_bound unmet, blind", rows)
			}
			for _, pp := range r.g5proofRows() {
				if pp.State != factoryd.ProofStored {
					t.Fatalf("rows = %+v, want every one stored", r.g5proofRows())
				}
			}
			comments := r.comments()
			if n := len(r.g5ProofOpened("t1")) + len(r.g5ProofOpened(gateRigPlan)); n != 0 || strings.Contains(strings.Join(comments, "\n"), "package size_bound") {
				t.Fatalf("%d events, comments %q; want no event and no code", n, comments)
			}
			step := r.timelineStep("gate_criteria")
			if got, _ := json.Marshal(step["holdouts"]); string(got) != tc.holdouts {
				t.Fatalf("the line's holdouts = %s, want %s", got, tc.holdouts)
			}
			stepJSON, _ := json.Marshal(step)
			rowsJSON, _ := json.Marshal(rows)
			surfaces := map[string]string{"the comments": strings.Join(comments, "\n"), "the line": string(stepJSON), "the findings": strings.Join(res.Findings, "\n"), "the rows": string(rowsJSON)}
			for _, leak := range []string{"key_log", "TestKeyLog", "proofs/key_log", "Every key turn"} {
				for surface, text := range surfaces {
					if strings.Contains(text, leak) {
						t.Fatalf("%s carries %q: %s", surface, leak, text)
					}
				}
			}
		})
	}
}
