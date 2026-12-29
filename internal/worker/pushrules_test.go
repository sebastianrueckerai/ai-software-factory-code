package worker_test

import (
	"errors"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

// gitRules runs git in a real repository, as the session's push does: the
// rules judge what git itself answers, never a scripted listing.
type gitRules struct{ dir string }

func (g gitRules) Git(_ string, args ...string) (string, error) {
	return g.run(nil, args...)
}

func (g gitRules) RunGit(_ string, env []string, args ...string) (string, error) {
	return g.run(env, args...)
}

func (g gitRules) run(env []string, args ...string) (string, error) {
	cmd := exec.Command("git", args...) // #nosec G204 G702 -- the test's own repository and refs
	cmd.Dir = g.dir
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// commit makes one commit on the current branch with the files' contents.
func (g gitRules) commit(t *testing.T, message string, files map[string]string) string {
	t.Helper()
	for name, body := range files {
		if err := g.write(name, body); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := g.run(nil, "add", "-A"); err != nil {
		t.Fatalf("git add: %v: %s", err, out)
	}
	if out, err := g.run([]string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t"},
		"commit", "--allow-empty", "-m", message); err != nil {
		t.Fatalf("git commit: %v: %s", err, out)
	}
	head, err := g.run(nil, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(head)
}

func (g gitRules) write(name, body string) error {
	return writeRepoFile(g.dir, name, body)
}

// The rule program in .forgejo/layers is no workflow directory: a push
// that changes it passes. A push that changes anything else below
// .forgejo, or puts a file where the program's directory was, is refused.
func TestThePushRuleLetsTheRuleProgramChange(t *testing.T) {
	dir := t.TempDir()
	g := gitRules{dir: dir}
	for _, args := range [][]string{{"init", "-b", "main"}, {"config", "user.email", "t@t"}, {"config", "user.name", "t"}} {
		if out, err := g.run(nil, args...); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	base := g.commit(t, "base", map[string]string{".forgejo/workflows/pr.yml": "on: push\n", ".forgejo/layers/main.go": "package main\n", "README.md": "# repo\n"})
	reset := func() {
		t.Helper()
		if out, err := g.run(nil, "reset", "--hard", base); err != nil {
			t.Fatalf("reset: %v: %s", err, out)
		}
	}
	for name, c := range map[string]struct {
		change  func() string
		refused bool
	}{
		"the program changes": {func() string {
			return g.commit(t, "a rule", map[string]string{".forgejo/layers/main.go": "package main\n\nfunc main() {}\n", ".forgejo/layers/rule.go": "package main\n"})
		}, false},
		"a workflow beside the program changes": {func() string {
			return g.commit(t, "evil", map[string]string{".forgejo/layers/main.go": "package main\n// x\n", ".forgejo/workflows/pr.yml": "on: push\n  - evil\n"})
		}, true},
		"a file beside the program comes": {func() string {
			return g.commit(t, "beside", map[string]string{".forgejo/layersx": "x\n"})
		}, true},
		"the program's directory becomes a file": {func() string {
			if out, err := g.run(nil, "rm", "-rq", ".forgejo/layers"); err != nil {
				t.Fatalf("git rm: %v: %s", err, out)
			}
			return g.commit(t, "a file", map[string]string{".forgejo/layers": "x\n"})
		}, true},
	} {
		head := c.change()
		err := worker.RefuseWorkflowDirChange(g, dir, base, "", head)
		if c.refused != errors.Is(err, worker.ErrPushRefused) || !c.refused && err != nil {
			t.Errorf("%s: %v, want refused %v", name, err, c.refused)
		}
		reset()
	}
}

// A stage's card may merge main itself, so a workflow directory as main holds it passes. The card's own
// change of one does not.
func TestThePushRuleTakesTheWorkflowsOfTheBranchASessionMerged(t *testing.T) {
	dir := t.TempDir()
	g := gitRules{dir: dir}
	for _, args := range [][]string{{"init", "-b", "main"}, {"config", "user.email", "t@t"}, {"config", "user.name", "t"}} {
		if out, err := g.run(nil, args...); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	const pr = ".forgejo/workflows/pr.yml"
	base := g.commit(t, "base", map[string]string{pr: "v1\n"})
	main := g.commit(t, "main moves on", map[string]string{pr: "v2\n"})
	own := g.commit(t, "the card's own", map[string]string{pr: "v3\n"})
	for name, c := range map[string]struct {
		trunk, head string
		refused     bool
	}{
		"as the merged branch holds it": {main, main, false},
		"the card's own change":         {main, own, true},
		"no other branch":               {"", main, true},
	} {
		err := worker.RefuseWorkflowDirChange(g, dir, base, c.trunk, c.head)
		if c.refused != errors.Is(err, worker.ErrPushRefused) || !c.refused && err != nil {
			t.Errorf("%s: %v, want refused %v", name, err, c.refused)
		}
	}
}

// A stage's card may merge main itself, or the stage's last card its branch. The migrations that come with
// the merge are no push of the card: a removal beside the card's code, a statement that main's file holds and
// a name of an older rule pass. The card's own still do not.
func TestThePushRulesTakeTheMigrationsOfTheBranchASessionMerged(t *testing.T) {
	const set = "internal/schema/migrations/factoryd/"
	globs := []string{"internal/schema/migrations/**"}
	dir := t.TempDir()
	g := gitRules{dir: dir}
	for _, args := range [][]string{{"init", "-b", "main"}, {"config", "user.email", "t@t"}, {"config", "user.name", "t"}} {
		if out, err := g.run(nil, args...); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	base := g.commit(t, "base", map[string]string{"main.go": "package main\n"})
	trunk := g.commit(t, "main moves on", map[string]string{set + "20261201120000_x_removal.sql": "DROP TABLE a;\n", set + "0009_old.sql": "SELECT 1;\n", schema.PolicySchemaPath: "DROP TABLE b;\n"})
	merged := g.commit(t, "the card's code on it", map[string]string{"own.go": "package main\n", schema.PolicySchemaPath: "DROP TABLE b;\nSELECT 2;\n"})
	own := g.commit(t, "the card's own removal", map[string]string{set + "20261202120000_y_removal.sql": "DROP TABLE c;\n", set + "0010_own.sql": "SELECT 1;\n"})
	for name, c := range map[string]struct {
		trunk, head       string
		removing, misname bool
	}{
		"with the merged branch":    {trunk, merged, false, false},
		"with none":                 {"", merged, true, true},
		"the card's own, beside it": {trunk, own, true, true},
	} {
		if err := worker.RefuseRemovingMigrations(g, dir, base, c.trunk, c.head); errors.Is(err, worker.ErrPushRefused) != c.removing || !c.removing && err != nil {
			t.Errorf("%s: the removal rule: %v, want refused %t", name, err, c.removing)
		}
		if err := worker.RefuseMisnamedMigrations(g, globs, dir, base, c.trunk, c.head); errors.Is(err, worker.ErrPushRefused) != c.misname || !c.misname && err != nil {
			t.Errorf("%s: the name rule: %v, want refused %t", name, err, c.misname)
		}
	}
}

// The files that steer a session are those that the harness or the worker reads from the clone. What only
// takes effect once main has it is none of them.
func TestTheFilesThatSteerASession(t *testing.T) {
	for p, want := range map[string]bool{
		"AGENTS.md": true, "web/AGENTS.md": true, "CLAUDE.md": true, "docs/CONTEXT.md": true, "opencode.json": true, "opencode.jsonc": true,
		".opencode/agent/a.md": true, ".opencode/plugins/a.ts": true, "check": true,
		"web/check": false, "web/opencode.json": false, ".claude/skills/a/SKILL.md": false, "internal/prompts/a.md": false, "factory/policy.yaml": false,
		"factory/images.yaml": false, ".forgejo/workflows/pr.yml": false, "README.md": false,
	} {
		if got := worker.SteersSessions(p); got != want {
			t.Errorf("%s steers a session: %t, want %t", p, got, want)
		}
	}
}

// TestAMergeRefusesToChangeTheFactoryRules walks a session's push through
// the rules that guard the factory's own parts: a workflow directory
// change and a misnamed migration are refused where the work can revert
// them, and a merge whose tree matches main's merges truly (two parents)
// instead of lying about what was reviewed.
func TestAMergeRefusesToChangeTheFactoryRules(t *testing.T) {
	dir := t.TempDir()
	g := gitRules{dir: dir}
	for _, args := range [][]string{{"init", "-b", "main"}, {"config", "user.email", "t@t"}, {"config", "user.name", "t"}} {
		if out, err := g.run(nil, args...); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	g.commit(t, "base", map[string]string{"README.md": "# repo\n", ".forgejo/pr.yml": "on: push\n", "internal/x/migrations/20261201090000_init.sql": "select 1;\n", "pins.txt": "golang:1.26\n"})
	base := g.commit(t, "base2", nil)
	if out, err := g.run(nil, "branch", "agent", "main"); err != nil {
		t.Fatalf("branch: %v: %s", err, out)
	}
	if out, err := g.run(nil, "checkout", "agent"); err != nil {
		t.Fatalf("checkout: %v: %s", err, out)
	}

	// the workflow directory changes: the push is refused, the work reverts
	head := g.commit(t, "evil", map[string]string{".forgejo/pr.yml": "on: push\n  - evil\n"})
	if err := worker.RefuseWorkflowDirChange(g, dir, base, "", head); err == nil || !errors.Is(err, worker.ErrPushRefused) {
		t.Fatalf("a workflow change: %v, want the push refused", err)
	}

	// a migration in a named directory that skips the naming rule is
	// refused: migrations are numbered by time, never by hand
	head = g.commit(t, "sql", map[string]string{"internal/x/migrations/3.sql": "select 2;\n"})
	if err := worker.RefuseMisnamedMigrations(g, []string{"internal/*/migrations/**"}, dir, base, "", head); err == nil || !errors.Is(err, worker.ErrPushRefused) {
		t.Fatalf("a misnamed migration: %v, want the push refused", err)
	}

	// a well-named migration passes
	if out, err := g.run(nil, "reset", "--hard", "HEAD~1"); err != nil {
		t.Fatalf("reset: %v: %s", err, out)
	}
	head = g.commit(t, "sql", map[string]string{"internal/x/migrations/20261211120000_more.sql": "select 3;\n"})
	if err := worker.RefuseMisnamedMigrations(g, []string{"internal/*/migrations/**"}, dir, base, "", head); err != nil {
		t.Fatalf("a named migration: %v", err)
	}

	// the agent changes a pin its card adapts the code to: refused
	pinned := g.commit(t, "pin", map[string]string{"pins.txt": "golang:1.25\n"})
	if err := worker.RefusePinChange(g, []string{"pins.txt"}, dir, base, "", pinned); !errors.Is(err, worker.ErrPushRefused) {
		t.Fatalf("a changed pin: %v, want the push refused", err)
	}
	if out, err := g.run(nil, "reset", "--hard", "HEAD~1"); err != nil {
		t.Fatalf("reset: %v: %s", err, out)
	}

	// the bases: the agent's fork point with main's head
	mainHead := base
	bases := worker.ReadMainBases(g, dir, base, mainHead, "agent")
	if bases.Start != base || bases.Fork != base || bases.StartErr != nil || bases.ForkErr != nil {
		t.Fatalf("bases = %+v, want both at the shared base", bases)
	}

	// main has not moved: the push stays the agent's linear head, the
	// guard untouched
	pushed, guard, err := worker.SyncMerge(g, dir, head, "", base, base, mainHead, nil, "merge the work")
	if err != nil {
		t.Fatalf("SyncMerge on an unmoved main: %v", err)
	}
	if pushed != head || guard != base {
		t.Fatalf("linear push = %s/%s, want the agent's head %s and the guard %s", pushed, guard, head, base)
	}

	// main moved while the session ran, and the agent's work already
	// contains main's change: the push becomes a true merge commit whose
	// second parent is main's head, and the guard moves to main's head
	if out, err := g.run(nil, "checkout", "main"); err != nil {
		t.Fatalf("checkout main: %v: %s", err, out)
	}
	mainHead = g.commit(t, "main moved", map[string]string{"docs/notes.md": "main's note\n", "pins.txt": "golang:1.27\n"})
	if out, err := g.run(nil, "checkout", "agent"); err != nil {
		t.Fatalf("checkout agent: %v: %s", err, out)
	}
	head = g.commit(t, "the same note", map[string]string{"docs/notes.md": "main's note\n", "pins.txt": "golang:1.27\n"})
	// main's own pin move, carried by the agent's pull of main, passes
	if err := worker.RefusePinChange(g, []string{"pins.txt"}, dir, base, mainHead, head); err != nil {
		t.Fatalf("main's pin move carried: %v", err)
	}
	tree, err := g.run(nil, "rev-parse", "HEAD^{tree}")
	if err != nil {
		t.Fatal(err)
	}
	pushed, guard, err = worker.SyncMerge(g, dir, "agent", strings.TrimSpace(tree), base, base, mainHead,
		[]string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t"}, "merge the work")
	if err != nil {
		t.Fatalf("SyncMerge: %v", err)
	}
	parents, err := g.run(nil, "rev-list", "--parents", "-n", "1", pushed)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(parents); len(got) != 3 || got[1] != base || got[2] != mainHead {
		t.Fatalf("merge %s has parents %q, want the base and main's head", pushed, got[1:])
	}
	if guard != mainHead {
		t.Fatalf("guard = %s, want main's head %s", guard, mainHead)
	}
}

// A pin file passes as the session started on it, or as the clean merge of
// that with main's. An agent's own line on top of the merge, main's whole
// file in place of the move, and a merge with a conflict do not.
func TestAPinFilePassesOnlyAsTheFactoryOrACleanMergeWroteIt(t *testing.T) {
	const base = "go 1.26.10\na\nb\nc\nd\nnode 24.1\n"
	const moved = "go 1.26.11\na\nb\nc\nd\nnode 24.1\n"
	for name, tc := range map[string]struct {
		main, head string
		merged     bool // the session merged main
		refused    bool
	}{
		"untouched, main not merged":        {"go 1.26.10\na\nb\nc\nd\nnode 24.2\n", moved, false, false},
		"the clean merge":                   {"go 1.26.10\na\nb\nc\nd\nnode 24.2\n", "go 1.26.11\na\nb\nc\nd\nnode 24.2\n", true, false},
		"an edit on top of the clean merge": {"go 1.26.10\na\nb\nc\nd\nnode 24.2\n", "go 1.26.11\na\nevil\nc\nd\nnode 24.2\n", true, true},
		"main's file without the move":      {"go 1.26.10\na\nb\nc\nd\nnode 24.2\n", "go 1.26.10\na\nb\nc\nd\nnode 24.2\n", true, true},
		"a conflict the agent resolved":     {"go 1.26.12\na\nb\nc\nd\nnode 24.1\n", "go 1.26.12\na\nb\nc\nd\nnode 24.1\n", true, true},
		"an edit without a merge":           {base, "go 1.26.11\na\nevil\nc\nd\nnode 24.1\n", false, true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			g := gitRules{dir: dir}
			git := func(args ...string) {
				t.Helper()
				if out, err := g.run(nil, args...); err != nil {
					t.Fatalf("git %v: %v: %s", args, err, out)
				}
			}
			git("init", "-b", "main")
			fork := g.commit(t, "base", map[string]string{"pins.txt": base})
			tip := g.commit(t, "main moves", map[string]string{"pins.txt": tc.main})
			git("checkout", "-b", "card", fork)
			start := g.commit(t, "the move", map[string]string{"pins.txt": moved})
			head := g.commit(t, "the session", map[string]string{"pins.txt": tc.head, "main.go": "package main\n"})
			if !tc.merged {
				tip = ""
			}
			err := worker.RefusePinChange(g, []string{"pins.txt"}, dir, start, tip, head)
			if errors.Is(err, worker.ErrPushRefused) != tc.refused || err != nil && !tc.refused {
				t.Errorf("the push: %v, want refused %v", err, tc.refused)
			}
			if left, err := filepath.Glob(filepath.Join(dir, ".merge_file_*")); err != nil || len(left) != 0 {
				t.Errorf("left behind %v (%v)", left, err)
			}
		})
	}
}

func writeRepoFile(dir, name, body string) error {
	if err := makeRepoDir(dir, name); err != nil {
		return err
	}
	return os.WriteFile(dir+"/"+name, []byte(body), 0o600)
}

func makeRepoDir(dir, name string) error {
	return os.MkdirAll(dir+"/"+path.Dir(name), 0o700)
}
