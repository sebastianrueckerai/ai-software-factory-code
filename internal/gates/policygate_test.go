package gates_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

func g1PolicyComment(t *testing.T, r *rig) string {
	t.Helper()
	c := r.comments()
	if len(c) != 1 {
		t.Fatalf("comments = %q, want the policy gate's one", c)
	}
	return c[0]
}

func g1StoredRisk(t *testing.T, r *rig) string {
	t.Helper()
	got, ok, err := r.pg.Task(t.Context(), r.task)
	if err != nil || !ok {
		t.Fatalf("task: %v %v", ok, err)
	}
	return got.RiskClass
}

func TestThePolicyGateClassesAChangeByTheMostSevereOfItsPaths(t *testing.T) {
	r := newRig(t, g1Classes(0))
	g1Pull(r, map[string]string{"internal/factoryd/store.go": "package x\n", "internal/factoryd/migrations/0016_x.sql": "select 1;\n", "k8s/factoryd.yaml": "a: b\n"})
	g1InGate(r, factoryd.GatePolicy)
	from := time.Now()
	g, err := g1Policy(r)
	if err != nil {
		t.Fatal(err)
	}
	mig := []string{"internal/factoryd/migrations/0016_x.sql"}
	if g.Class != "migration" || g.Outcome != policy.OutcomeRequiresApproval || !slices.Equal(g.Paths, mig) || !slices.Equal(g.Migrations, mig) {
		t.Fatalf("class %q outcome %q paths %q migrations %q", g.Class, g.Outcome, g.Paths, g.Migrations)
	}
	if g.Changed != 3 || g.Lines != 3 || g.Files != 3 || g.Insertions != 3 || g.Deletions != 0 || g.PolicyVersion != r.v.ID || g.Bound != r.v.Document.Tracks.Direct.LineBound {
		t.Fatalf("gate = %+v", g)
	}
	if want := []string{"internal/factoryd/migrations/0016_x.sql", "internal/factoryd/store.go"}; !slices.Equal(slices.Sorted(slices.Values(g.OutsideK8s)), want) {
		t.Fatalf("outside k8s = %q, want %q", g.OutsideK8s, want)
	}
	if c := g1PolicyComment(t, r); !strings.Contains(c, fmt.Sprintf("policy version %d", r.v.ID)) || !strings.Contains(c, "**migration**") ||
		!strings.Contains(c, "this change of 3 paths and 3 lines") {
		t.Fatalf("comment = %q", c)
	}
	if got := g1StoredRisk(t, r); got != "migration" {
		t.Fatalf("stored risk class = %q", got)
	}
	step := r.timelineStep("gate_policy")
	if step["class"] != "migration" || step["lines"] != float64(3) {
		t.Fatalf("gate_policy step = %v", step)
	}
	g1Started(r, "gate_policy", from)
}

func TestAChangeOverLargeLinesIsClassLargeAndAHumanMergesIt(t *testing.T) {
	r := newRig(t, g1Classes(50))
	g1Pull(r, map[string]string{"internal/a.go": g1Lines(30), "docs/b.md": g1Lines(30)})
	g, err := g1Policy(r)
	if err != nil {
		t.Fatal(err)
	}
	if g.Class != policy.ClassLarge || g.Outcome != policy.OutcomeRequiresApproval || g.Lines != 60 || g.LargeLines != 50 ||
		!slices.Equal(g.Paths, []string{"docs/b.md", "internal/a.go"}) {
		t.Fatalf("gate = %+v", g)
	}
	c := g1PolicyComment(t, r)
	for _, want := range []string{"this change of 2 paths and 60 lines in risk class **large**: a human approves its merge.",
		"over the policy's 50 lines: a human merges it with “Merge it”, or returns it to the agent with “Send it back”."} {
		if !strings.Contains(c, want) {
			t.Errorf("comment lacks %q: %s", want, c)
		}
	}
	if got := g1StoredRisk(t, r); got != policy.ClassLarge {
		t.Fatalf("stored risk class = %q", got)
	}
}

func TestAnAgentsChangeToAForbiddenPathIsForbidden(t *testing.T) {
	r := newRig(t, g1Classes(0))
	g1Pull(r, map[string]string{".forgejo/workflows/ci.yml": "on: push\n", "deploy/smoke.sh": "true\n"})
	g, err := g1Policy(r)
	if err != nil {
		t.Fatal(err)
	}
	if g.Class != "forbidden" || g.Outcome != policy.OutcomeForbidden || g.Factory || !slices.Equal(g.Paths, []string{".forgejo/workflows/ci.yml"}) {
		t.Fatalf("gate = %+v", g)
	}
	if c := g1PolicyComment(t, r); !strings.Contains(c, "Agents may not change these paths:\n- `.forgejo/workflows/ci.yml`") {
		t.Fatalf("comment = %q", c)
	}
}

func TestThePolicyGateCountsAPathTheDiffParserMissesFromTheFileList(t *testing.T) {
	r := newRig(t, g1Classes(0))
	g1Pull(r, map[string]string{"README.md": "x\n"})
	g1Serve(r, "diff --git garbled\n@@ -0,0 +1 @@\n+x\n", `{"filename":".forgejo/workflows/z.yml","additions":1}`)
	g, err := g1Policy(r)
	if err != nil {
		t.Fatal(err)
	}
	if g.Class != "forbidden" || g.Lines != 1 {
		t.Fatalf("gate = %+v", g)
	}
}

func TestThePolicyGateReadsAQuotedPathOfTheDiff(t *testing.T) {
	r := newRig(t, g1Classes(0))
	g1Pull(r, map[string]string{"README.md": "x\n"})
	g1Serve(r, "diff --git \"a/.forgejo/workflows/a\\\"b.yml\" \"b/.forgejo/workflows/a\\\"b.yml\"\nnew file mode 100644\n--- /dev/null\n+++ \"b/.forgejo/workflows/a\\\"b.yml\"\n@@ -0,0 +1 @@\n+on: push\n",
		`{"filename":".forgejo/workflows/a\"b.yml","additions":1,"status":"added"}`)
	g, err := g1Policy(r)
	if err != nil {
		t.Fatal(err)
	}
	if g.Class != "forbidden" || !slices.Equal(g.Paths, []string{`.forgejo/workflows/a"b.yml`}) || g.Lines != 1 {
		t.Fatalf("gate = %+v", g)
	}
}

func TestARenameOutOfAGuardedDirectoryCountsTheOldPath(t *testing.T) {
	for name, tc := range map[string]struct{ diff, old string }{
		"to the root":    {"diff --git a/.forgejo/workflows/ci.yml b/ci.yml\nsimilarity index 100%\nrename from .forgejo/workflows/ci.yml\nrename to ci.yml\n", ".forgejo/workflows/ci.yml"},
		"to another dir": {"diff --git a/.forgejo/workflows/x.yml b/docs/x.yml\nsimilarity index 100%\nrename from .forgejo/workflows/x.yml\nrename to docs/x.yml\n", ".forgejo/workflows/x.yml"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, g1Classes(0))
			g1Pull(r, map[string]string{"README.md": "x\n"})
			g1Serve(r, tc.diff)
			g, err := g1Policy(r)
			if err != nil {
				t.Fatal(err)
			}
			if g.Class != "forbidden" || g.Outcome != policy.OutcomeForbidden || !slices.Equal(g.Paths, []string{tc.old}) {
				t.Fatalf("gate = %+v, want forbidden at %q", g, tc.old)
			}
		})
	}
}

func g1Unread(lines int) string {
	return fmt.Sprintf("the diff of %d changed lines is longer than 8 MiB, the most the factory reads: no anti-cheat scan, model review or audit reads it. Review the change yourself, or replan the card.", lines)
}

func TestADiffPastTheReadBoundIsUnreadAndNeedsAHuman(t *testing.T) {
	r := newRig(t, g1Classes(0))
	g1Pull(r, map[string]string{"README.md": "x\n"})
	g1Serve(r, strings.Repeat("d", 8<<20+1), `{"filename":"internal/a.go","additions":210000,"deletions":0}`)
	g, err := g1Policy(r)
	if err != nil {
		t.Fatal(err)
	}
	if g.Class != "normal" || g.Outcome != policy.OutcomeRequiresApproval || g.Unread != g1Unread(210000) || g.Lines != 210000 || len(g.Cheats) != 0 {
		t.Fatalf("gate = %+v", g)
	}
	if c := g1PolicyComment(t, r); !strings.Contains(c, g1Unread(210000)) {
		t.Fatalf("comment = %q", c)
	}
	if step := r.timelineStep("gate_policy"); step["unread"] != g1Unread(210000) {
		t.Fatalf("step = %v", step)
	}
	g.MergeRule = policy.MergeAuto
	strict := true
	ok, _, unmet := factoryd.AutoMerge(factoryd.GateResults{Policy: g, ChecksPassed: true, Reproduction: factoryd.ReproResult{Ran: true, BaseExit: 2}},
		factoryd.Review{Verdict: "approve", StrictImprovement: &strict}, "api")
	if ok || !slices.Equal(unmet, []string{g1Unread(210000)}) {
		t.Fatalf("AutoMerge = %t, unmet %q", ok, unmet)
	}
}

func TestADiffPastTheReadBoundCountsTheFileList(t *testing.T) {
	r := newRig(t, g1Classes(0))
	g1Pull(r, map[string]string{"README.md": "x\n"})
	g1Serve(r, strings.Repeat("d", 8<<20+1), `{"filename":"a/pg/x_test.go","additions":300,"deletions":2}`, `{"filename":"a/pg/pg.go","additions":50}`)
	g, err := g1Policy(r)
	if err != nil {
		t.Fatal(err)
	}
	if g.Class != "normal" || g.Lines != 352 || g.Insertions != 350 || g.Deletions != 2 || g.Files != 2 || g.Unread != g1Unread(352) ||
		!slices.Equal(g.OutsideK8s, []string{"a/pg/x_test.go", "a/pg/pg.go"}) {
		t.Fatalf("gate = %+v", g)
	}
}
