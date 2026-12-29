package gates_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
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
	r := newRig(t, g1Classes())
	g1Pull(r, map[string]string{"internal/factoryd/store.go": "package x\n", "internal/factoryd/migrations/0016_x.sql": "select 1;\n", "k8s/factoryd.yaml": "a: b\n"})
	from := g1InGate(r, gateresults.GatePolicy)
	g, err := g1Policy(r)
	if err != nil {
		t.Fatal(err)
	}
	// a migration's class hides no other class of the change that may keep a human
	if g.Class != "high" || g.Outcome != policy.OutcomeRequiresApproval || !slices.Equal(g.Paths, []string{"k8s/factoryd.yaml"}) || !slices.Equal(g.Migrations, []string{"internal/factoryd/migrations/0016_x.sql"}) {
		t.Fatalf("class %q outcome %q paths %q migrations %q", g.Class, g.Outcome, g.Paths, g.Migrations)
	}
	if g.Changed != 3 || g.Lines != 3 || g.Files != 3 || g.Insertions != 3 || g.Deletions != 0 || g.PolicyVersion != r.v.ID || g.Bound != r.v.Document.Tracks.Direct.LineBound {
		t.Fatalf("gate = %+v", g)
	}
	if want := []string{"internal/factoryd/migrations/0016_x.sql", "internal/factoryd/store.go"}; !slices.Equal(slices.Sorted(slices.Values(g.OutsideK8s)), want) {
		t.Fatalf("outside k8s = %q, want %q", g.OutsideK8s, want)
	}
	if c := g1PolicyComment(t, r); !strings.Contains(c, fmt.Sprintf("policy version %d", r.v.ID)) || !strings.Contains(c, "**high**") ||
		!strings.Contains(c, "this change of 3 paths and 3 lines") {
		t.Fatalf("comment = %q", c)
	}
	if got := g1StoredRisk(t, r); got != "high" {
		t.Fatalf("stored risk class = %q", got)
	}
	step := r.timelineStep("gate_policy")
	if step["class"] != "high" || step["lines"] != float64(3) {
		t.Fatalf("gate_policy step = %v", step)
	}
	g1Started(r, "gate_policy", from)
}

// No number of lines sends a change to a human.
func TestALongChangeKeepsTheClassOfItsPaths(t *testing.T) {
	r := newRig(t, g1Tree(policy.MergeAuto))
	g1Pull(r, map[string]string{"internal/a.go": g1Lines(3000), "docs/b.md": g1Lines(3000)})
	g, err := g1Policy(r)
	if err != nil {
		t.Fatal(err)
	}
	if g.Class != policy.ClassNormal || g.Outcome != policy.OutcomeAuto || g.Lines != 6000 {
		t.Fatalf("gate = %+v, want class normal with 6000 lines and no human", g)
	}
}

// Under the merge rule auto a migration alone needs no human, and one beside a
// path whose class keeps a human hides that class not.
func TestAMigrationNeedsNoHumanAtFullAutoAndHidesNoStricterClass(t *testing.T) {
	const migration = "internal/factoryd/migrations/20261201120000_x.sql"
	for name, c := range map[string]struct {
		rule           string
		files          map[string]string
		class, outcome string
	}{
		"full auto":            {policy.MergeAuto, map[string]string{migration: "SELECT 1;\n", "a.go": "package a\n"}, "migration", policy.OutcomeAuto},
		"the merge rule human": {policy.MergeHuman, map[string]string{migration: "SELECT 1;\n", "a.go": "package a\n"}, "migration", policy.OutcomeRequiresApproval},
		"beside a prompt":      {policy.MergeAuto, map[string]string{migration: "SELECT 1;\n", "internal/prompts/a.md": "a\n"}, "prompts", policy.OutcomeRequiresApproval},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, func(tr *policy.Tree) {
				g1Tree(c.rule)(tr)
				d := &tr.Document.Risk
				d.Classes = append(d.Classes[:len(d.Classes):len(d.Classes)], policy.RiskClass{Name: "prompts", Outcome: policy.OutcomeRequiresApproval, Human: true})
				d.Classes[len(d.Classes)-1], d.Classes[len(d.Classes)-2] = d.Classes[len(d.Classes)-2], d.Classes[len(d.Classes)-1]
				d.Rules = append(d.Rules, policy.RiskRule{Class: "prompts", Paths: []string{"internal/prompts/**"}})
			})
			g1Pull(r, c.files)
			g, err := g1Policy(r)
			if err != nil {
				t.Fatal(err)
			}
			if g.Class != c.class || g.Outcome != c.outcome || !slices.Equal(g.Migrations, []string{migration}) {
				t.Fatalf("gate = %+v, want class %s with outcome %s and the migration named", g, c.class, c.outcome)
			}
		})
	}
}

// A lock file's lines count toward no size: one line of a manifest and 60
// of its lock file is a change of 1 line, while the
// lock file's path still counts toward the class.
func TestALockFilesLinesCountTowardNoSize(t *testing.T) {
	r := newRig(t, g1Classes())
	g1Pull(r, map[string]string{"web/package.json": g1Lines(1), "web/package-lock.json": g1Lines(60)})
	g, err := g1Policy(r)
	if err != nil {
		t.Fatal(err)
	}
	if g.Changed != 2 || g.Lines != 1 || g.Files != 1 || g.Insertions != 1 || g.Deletions != 0 ||
		!slices.Equal(g.Paths, []string{"web/package-lock.json", "web/package.json"}) {
		t.Fatalf("gate = %+v", g)
	}
	if c := g1PolicyComment(t, r); !strings.Contains(c, "this change of 2 paths and 1 lines") {
		t.Fatalf("comment = %q", c)
	}
}

func TestAnAgentsChangeToAForbiddenPathIsForbidden(t *testing.T) {
	r := newRig(t, g1Classes())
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

// A path the diff names in a way the parser could miss still counts: a rename out of a guarded
// directory by its old path, a quoted path by its unquoted name.
func TestARenameOutOfAGuardedDirectoryCountsTheOldPath(t *testing.T) {
	for name, tc := range map[string]struct {
		diff, old string
		files     []string
	}{
		"to the root":    {"diff --git a/.forgejo/workflows/ci.yml b/ci.yml\nsimilarity index 100%\nrename from .forgejo/workflows/ci.yml\nrename to ci.yml\n", ".forgejo/workflows/ci.yml", nil},
		"to another dir": {"diff --git a/.forgejo/workflows/x.yml b/docs/x.yml\nsimilarity index 100%\nrename from .forgejo/workflows/x.yml\nrename to docs/x.yml\n", ".forgejo/workflows/x.yml", nil},
		"a quoted path": {"diff --git \"a/.forgejo/workflows/a\\\"b.yml\" \"b/.forgejo/workflows/a\\\"b.yml\"\nnew file mode 100644\n--- /dev/null\n+++ \"b/.forgejo/workflows/a\\\"b.yml\"\n@@ -0,0 +1 @@\n+on: push\n",
			`.forgejo/workflows/a"b.yml`, []string{`{"filename":".forgejo/workflows/a\"b.yml","additions":1,"status":"added"}`}},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, g1Classes())
			g1Pull(r, map[string]string{"README.md": "x\n"})
			g1Serve(r, tc.diff, tc.files...)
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
	r := newRig(t, g1Classes())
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
	ok, _, unmet := taskflow.AutoMerge(gateresults.GateResults{Policy: g, ChecksPassed: true, Reproduction: gateresults.ReproResult{Ran: true, BaseExit: 2}},
		gateresults.Review{Verdict: "approve", StrictImprovement: &strict}, "api")
	if ok || !slices.Equal(unmet, []string{g1Unread(210000)}) {
		t.Fatalf("AutoMerge = %t, unmet %q", ok, unmet)
	}
}

// The policy gate measures whether the pull request of an update card holds the
// factory's own move alone: by the changes of the head and of the move's commit,
// not by whether a session ran. A merge of main and an empty commit change
// nothing of it.
func TestThePolicyGateTellsTheFactorysOwnMove(t *testing.T) {
	const branch = "factory/t1"
	for name, tc := range map[string]struct {
		source string
		then   func(r *rig, fork string)
		own    bool
	}{
		"the move": {kernel.SourceBump, func(*rig, string) {}, true},
		"an empty commit that runs the checks again": {kernel.SourceBump, func(r *rig, fork string) { r.fj.Commit(fork, branch, "again", nil) }, true},
		"main merged in": {kernel.SourceBump, func(r *rig, fork string) {
			r.fj.Commit(repoFull, "main", "another card", map[string]string{"other.go": "package x\n"})
			sync, err := run[activityio.SyncResult](r.t, r, stepnames.ActivitySyncWithMain, r.task, r.pr, r.fj.Branch(fork, branch))
			if err != nil || sync.To == "" {
				r.t.Fatalf("the merge of main: %+v, %v", sync, err)
			}
		}, true},
		"a session's file beside it": {kernel.SourceBump, func(r *rig, fork string) { r.fj.Commit(fork, branch, "fix", map[string]string{"x.go": "package x\n"}) }, false},
		"a session's edit of it": {kernel.SourceBump, func(r *rig, fork string) {
			r.fj.Commit(fork, branch, "fix", map[string]string{"go.mod": "go 1.26.12\n"})
		}, false},
		"a session's undo of a part": {kernel.SourceBump, func(r *rig, fork string) { r.fj.Commit(fork, branch, "fix", map[string]string{"list.txt": "go 1\n"}) }, false},
		"another card":               {kernel.SourceAPI, func(*rig, string) {}, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, g1Tree(policy.MergeAuto))
			r.fj.Commit(repoFull, "main", "the pins", map[string]string{"go.mod": "go 1.26.10\n", "list.txt": "go 1\n"})
			fork := r.f.Fork(kernel.Repo{Owner: "sf", Name: "repo"})
			if err := r.f.EnsureFork(t.Context(), kernel.Repo{Owner: "sf", Name: "repo"}); err != nil {
				t.Fatal(err)
			}
			full := fork.String()
			r.fj.SetBranch(full, branch, r.fj.Branch(repoFull, "main"))
			move := r.fj.Commit(full, branch, "the move", map[string]string{"go.mod": "go 1.26.11\n", "list.txt": "go 2\n"})
			r.pr = r.fj.AddPull(repoFull, full, branch, "main", r.fj.BotUser, "the move").Number
			r.card(func(c *kernel.Task) { c.Source = tc.source })
			if _, err := r.pg.Record(t.Context(), kernel.Event{Repository: repoFull, TaskID: r.task, Kind: kernel.EventBumpFiled, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd,
				Detail: map[string]any{"filed": map[string]any{"Head": move}}}); err != nil {
				t.Fatal(err)
			}
			tc.then(r, full)
			r.head = r.fj.Branch(full, branch)
			g, err := g1Policy(r)
			if err != nil || g.OwnMove != tc.own {
				t.Fatalf("own move %v, %v; want %v", g.OwnMove, err, tc.own)
			}
			if says := strings.Contains(g1PolicyComment(t, r), "holds the factory's own move alone"); says != tc.own {
				t.Errorf("the comment says so: %v, want %v", says, tc.own)
			}
		})
	}
}
