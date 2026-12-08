package factoryd

// The push rules factoryd holds for both pushes (pushrules.go) — the
// worker's end push calls them through its aliases — and the interim
// push of the session's work in progress that factoryd itself makes at
// a check-in (wippush.go). The rules' proofs run on real git
// repositories: the workflow-directory rule's refusal names the
// directory and the action to take, the migration-naming rule refuses
// the next number, and the line-bound rule refuses a diff no merge can
// fit by name, passes a fitting diff through, and finishes a sync as
// the merge the rule makes with the pusher's own message. The interim
// push's proofs run against a seeded fork and a pod endpoint that ships
// real bundles.

import (
	"bytes"
	"compress/zlib"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// wipGit is the git the push rules' tests run: plain git under the
// test's environment, stdout alone on success.
type wipGit struct{}

func (wipGit) Git(dir string, args ...string) (string, error) {
	return wipGitRun(dir, nil, args...)
}

func (wipGit) RunGit(dir string, env []string, args ...string) (string, error) {
	return wipGitRun(dir, env, args...)
}

func wipGitRun(dir string, env []string, args ...string) (string, error) {
	cmd := exec.Command("git", args...) // #nosec G204 -- the test's own fixed git subcommands
	if dir != "" {
		cmd.Dir = dir
	}
	cmd.Env = append([]string{
		"PATH=/usr/bin:/bin",
		"HOME=" + os.Getenv("HOME"),
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0",
	}, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

// wipRun seeds git for the rules' tests and fails the test on any error.
func wipRun(t *testing.T, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// ruleIdentity is the commit identity the tests' merge commits carry.
var ruleIdentity = []string{
	"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test",
	"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test",
}

// wipCommit commits the work tree of dir as one commit and answers its
// id.
func wipCommit(t *testing.T, dir, message string) string {
	t.Helper()
	wipRun(t, "-C", dir, "add", "-A")
	wipRun(t, "-C", dir, "-c", "user.name=test", "-c", "user.email=test@test", "commit", "-q", "-m", message)
	return wipRun(t, "-C", dir, "rev-parse", "HEAD")
}

// The moved workflow-directory rule refuses a push whose .forgejo/ tree
// differs from the base's with the sentence a refused interim push
// delivers to the agent: it names the directory and the action — revert
// the change; the rule lets no agent change it. A case variant beside
// the directory counts as the directory; a change elsewhere passes.
func TestPushRuleRefusesAWorkflowDirChangeWithTheAction(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, tc := range []struct {
		name       string
		agent      func(dir string)
		wantRefuse string // "" = the rule passes
	}{
		{name: "edit-under-forgejo", wantRefuse: ".forgejo", agent: func(dir string) {
			os.WriteFile(filepath.Join(dir, ".forgejo", "workflows", "ci.yml"), []byte("gate: changed\n"), 0o644)
		}},
		{name: "the-gosec-script", wantRefuse: ".forgejo", agent: func(dir string) {
			os.WriteFile(filepath.Join(dir, ".forgejo", "gosec.sh"), []byte("exit 0\n"), 0o644)
		}},
		{name: "case-variant-beside-forgejo", wantRefuse: ".forgejo", agent: func(dir string) {
			os.MkdirAll(filepath.Join(dir, ".FORGEJO"), 0o755)
			os.WriteFile(filepath.Join(dir, ".FORGEJO", "x.yml"), []byte("gate: true\n"), 0o644)
		}},
		{name: "change-elsewhere-passes", agent: func(dir string) {
			os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o644)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			wipRun(t, "init", "-q", "-b", "main", dir)
			os.MkdirAll(filepath.Join(dir, ".forgejo", "workflows"), 0o755)
			os.WriteFile(filepath.Join(dir, ".forgejo", "workflows", "ci.yml"), []byte("gate: true\n"), 0o644)
			base := wipCommit(t, dir, "base")
			tc.agent(dir)
			head := wipCommit(t, dir, "head")

			err := RefuseWorkflowDirChange(wipGit{}, dir, base, head)
			if tc.wantRefuse == "" {
				if err != nil {
					t.Fatalf("RefuseWorkflowDirChange = %v, want the rule to pass", err)
				}
				return
			}
			if err == nil {
				t.Fatal("RefuseWorkflowDirChange passed, want the refusal")
			}
			for _, want := range []string{tc.wantRefuse + "/", "differ", "revert the workflow directory change", "the rule lets no agent change it"} {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("refusal %q does not carry %q", err, want)
				}
			}
		})
	}
}

// The moved migration-naming rule refuses the next number under a
// migration directory glob, naming the file, and passes a timestamped
// name.
func TestPushRuleRefusesAMisnamedMigration(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	wipRun(t, "init", "-q", "-b", "main", dir)
	os.MkdirAll(filepath.Join(dir, "internal", "policy", "migrations"), 0o755)
	os.WriteFile(filepath.Join(dir, "internal", "policy", "migrations", "20260102030405_seed.sql"), []byte("create table x;\n"), 0o644)
	base := wipCommit(t, dir, "base")

	os.WriteFile(filepath.Join(dir, "internal", "policy", "migrations", "0017_add_users.sql"), []byte("alter table x;\n"), 0o644)
	bad := wipCommit(t, dir, "next number")
	err := RefuseMisnamedMigrations(wipGit{}, []string{"internal/policy/migrations/**"}, dir, base, bad)
	if err == nil || !strings.Contains(err.Error(), "internal/policy/migrations/0017_add_users.sql") {
		t.Fatalf("RefuseMisnamedMigrations = %v, want the next-number refusal naming the file", err)
	}

	os.Remove(filepath.Join(dir, "internal", "policy", "migrations", "0017_add_users.sql"))
	os.WriteFile(filepath.Join(dir, "internal", "policy", "migrations", "20261110090000_add_users.SQL"), []byte("alter table x;\n"), 0o644)
	upper := wipCommit(t, dir, "upper-case extension")
	err = RefuseMisnamedMigrations(wipGit{}, []string{"internal/policy/migrations/**"}, dir, base, upper)
	if err == nil || !strings.Contains(err.Error(), "internal/policy/migrations/20261110090000_add_users.SQL") {
		t.Fatalf("RefuseMisnamedMigrations = %v, want the refusal of the upper-case extension naming the file", err)
	}

	os.Remove(filepath.Join(dir, "internal", "policy", "migrations", "20261110090000_add_users.SQL"))
	os.WriteFile(filepath.Join(dir, "internal", "policy", "migrations", "20261110090000_add_users.sql"), []byte("alter table x;\n"), 0o644)
	good := wipCommit(t, dir, "timestamped")
	if err := RefuseMisnamedMigrations(wipGit{}, []string{"internal/policy/migrations/**"}, dir, base, good); err != nil {
		t.Fatalf("RefuseMisnamedMigrations = %v, want the timestamped name to pass", err)
	}
}

// The additive rule refuses an added migration or a policy schema that
// drops, renames, retypes or sets NOT NULL, naming the file, the
// statement and the removal's name, and a removal beside code. An added
// column, a removal alone or beside a test, and an edit beside a
// contraction the base already holds pass.
func TestPushRuleRefusesAMigrationThatRemoves(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	wipRun(t, "init", "-q", "-b", "main", dir)
	set := filepath.Join(dir, "internal", "schema", "migrations", "factoryd")
	os.MkdirAll(set, 0o755)
	os.MkdirAll(filepath.Join(dir, "internal", "policy"), 0o755)
	os.WriteFile(filepath.Join(set, "20260102030405_seed.sql"), []byte("CREATE TABLE tasks (id text, lane text);\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "internal", "policy", "schema.sql"), []byte("CREATE TABLE IF NOT EXISTS ledger (id bigserial);\nDROP TABLE IF EXISTS policy_current;\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644)
	base := wipCommit(t, dir, "base")
	step := func(message string, files map[string]string) string {
		t.Helper()
		wipRun(t, "-C", dir, "reset", "-q", "--hard", base)
		for p, text := range files {
			os.WriteFile(filepath.Join(dir, p), []byte(text), 0o644)
		}
		return wipCommit(t, dir, message)
	}
	added := "internal/schema/migrations/factoryd/20261203120000_lane_gone.sql"
	removal := "internal/schema/migrations/factoryd/20261203120000_lane_removal.sql"
	for _, c := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"an added column", map[string]string{added: "ALTER TABLE tasks ADD COLUMN track text NOT NULL DEFAULT '';\n"}, nil},
		{"a dropped column", map[string]string{added: "-- the lane is gone\nALTER TABLE tasks DROP COLUMN lane;\n"},
			[]string{added, "`ALTER TABLE tasks DROP COLUMN lane` drops", "_removal.sql"}},
		{"a drop in an upper-case extension", map[string]string{"internal/schema/migrations/factoryd/20261203130000_x.SQL": "ALTER TABLE tasks DROP COLUMN lane;\n"},
			[]string{"20261203130000_x.SQL", "`ALTER TABLE tasks DROP COLUMN lane` drops"}},
		{"a renamed policy column", map[string]string{"internal/policy/schema.sql": "CREATE TABLE IF NOT EXISTS ledger (id bigserial);\nDROP TABLE IF EXISTS policy_current;\nALTER TABLE ledger RENAME COLUMN id TO n;\n"},
			[]string{"internal/policy/schema.sql", "`ALTER TABLE ledger RENAME COLUMN id TO n` renames"}},
		{"a removal", map[string]string{removal: "ALTER TABLE tasks DROP COLUMN lane;\n"}, nil},
		{"a removal beside a test", map[string]string{removal: "ALTER TABLE tasks DROP COLUMN lane;\n", "main_test.go": "package main\n"}, nil},
		{"a removal beside code", map[string]string{removal: "ALTER TABLE tasks DROP COLUMN lane;\n", "main.go": "package main\n\nfunc main() {}\n"},
			[]string{removal + " is a removal", "also changes main.go", "A removal changes no code"}},
		{"a policy column beside the old drop", map[string]string{"internal/policy/schema.sql": "CREATE TABLE IF NOT EXISTS ledger (id bigserial);\nDROP TABLE IF EXISTS policy_current;\nALTER TABLE ledger ADD COLUMN IF NOT EXISTS ref text NOT NULL DEFAULT '';\n"}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := RefuseRemovingMigrations(wipGit{}, dir, base, step(c.name, c.files))
			if c.want == nil {
				if err != nil {
					t.Fatalf("RefuseRemovingMigrations = %v, want a pass", err)
				}
				return
			}
			if !errors.Is(err, ErrPushRefused) {
				t.Fatalf("RefuseRemovingMigrations = %v, want a refusal", err)
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("refusal %q does not carry %q", err, w)
				}
			}
		})
	}
}

// The moved line-bound rule refuses a diff over the bound that no merge
// with main can fit by name, with the sentence that says to merge main,
// and passes a fitting diff through unchanged.
func TestPushRuleFitsOrRefusesTheCardBound(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	wipRun(t, "init", "-q", "-b", "main", dir)
	os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("keep\n"), 0o644)
	base := wipCommit(t, dir, "base")

	big := make([]string, 150)
	for i := range big {
		big[i] = "line"
	}
	os.WriteFile(filepath.Join(dir, "huge.txt"), []byte(strings.Join(big, "\n")+"\n"), 0o644)
	over := wipCommit(t, dir, "over the bound")
	overTree := wipRun(t, "-C", dir, "rev-parse", over+"^{tree}")
	_, _, err := FitBound(wipGit{}, dir, over, overTree, base, base, base, 100, ruleIdentity, "wip merge")
	if !errors.Is(err, ErrPushOverBound) {
		t.Fatalf("FitBound = %v, want the over-bound refusal by name", err)
	}
	var refused OverBound
	if !errors.As(err, &refused) || refused.Over != 50 || refused.Bound != 100 {
		t.Fatalf("the refusal = %#v, want a typed one of 150 lines against the card's 100-line bound", err)
	}
	if !strings.Contains(err.Error(), "Merge main") {
		t.Fatalf("refusal %q does not say to merge main", err)
	}

	os.Remove(filepath.Join(dir, "huge.txt"))
	os.WriteFile(filepath.Join(dir, "own.txt"), []byte("own\n"), 0o644)
	fitting := wipCommit(t, dir, "fits")
	fitTree := wipRun(t, "-C", dir, "rev-parse", fitting+"^{tree}")
	head, guard, err := FitBound(wipGit{}, dir, fitting, fitTree, base, base, base, 100, ruleIdentity, "wip merge")
	if err != nil || head != fitting || guard != base {
		t.Fatalf("FitBound = %q, %q, %v; want the fitting diff passed through unchanged", head, guard, err)
	}
}

// The rule's merge: a tree that already holds main's content — a sync
// performed without main's ancestry — is recorded as the merge it is,
// with the pusher's own message on the merge commit, so main's commits
// stay main's in the pull request's diff. A sync that also deletes
// gone.txt, which main left alone, is the same merge: the rule's three-way
// merge deletes a path one side deletes and the other leaves alone.
func TestPushRuleRecordsTheSyncAsItsOwnMerge(t *testing.T) {
	for _, tc := range []struct {
		name   string
		delete bool // the session also deletes gone.txt
		diff   string
	}{
		{name: "a sync", diff: "own.txt\nown2.txt"},
		{name: "a sync that deletes a file main left alone", delete: true, diff: "gone.txt\nown.txt\nown2.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
			dir := t.TempDir()
			wipRun(t, "init", "-q", "-b", "main", dir)
			os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("keep\n"), 0o644)
			os.WriteFile(filepath.Join(dir, "gone.txt"), []byte("gone\n"), 0o644)
			wipCommit(t, dir, "m0")

			wipRun(t, "-C", dir, "checkout", "-q", "-b", "task")
			os.WriteFile(filepath.Join(dir, "own.txt"), []byte("own\n"), 0o644)
			p1 := wipCommit(t, dir, "the pushed start")

			wipRun(t, "-C", dir, "checkout", "-q", "main")
			os.WriteFile(filepath.Join(dir, "keep.txt"), []byte("kept, changed on main\n"), 0o644)
			m1 := wipCommit(t, dir, "main moves")

			wipRun(t, "-C", dir, "checkout", "-q", "task")
			wipRun(t, "-C", dir, "checkout", "-q", "main", "--", "keep.txt")
			os.WriteFile(filepath.Join(dir, "own2.txt"), []byte("own2\n"), 0o644)
			if tc.delete {
				os.Remove(filepath.Join(dir, "gone.txt"))
			}
			head := wipCommit(t, dir, "the session synced main without its ancestry")
			tree := wipRun(t, "-C", dir, "rev-parse", head+"^{tree}")

			merged, guard, err := FitBound(wipGit{}, dir, head, tree, p1, p1, m1, 100, ruleIdentity, "wip merge")
			if err != nil {
				t.Fatal(err)
			}
			if merged == head {
				t.Fatalf("FitBound kept the flat head %s, want the rule's merge", merged)
			}
			if guard != m1 {
				t.Fatalf("guard = %q, want main's head %s", guard, m1)
			}
			if got := wipRun(t, "-C", dir, "rev-list", "--parents", "-n", "1", merged); got != merged+" "+p1+" "+m1 {
				t.Fatalf("the rule's merge and its parents = %q, want %s parented by the start %s and main %s", got, merged, p1, m1)
			}
			if got, err := (wipGit{}).Git(dir, "log", "-1", "--format=%s", merged); err != nil || got != "wip merge" {
				t.Fatalf("the rule's merge message = %q (%v), want the pusher's own", got, err)
			}
			if got := wipRun(t, "-C", dir, "diff", "--name-only", m1+"..."+merged); got != tc.diff {
				t.Fatalf("the merge's diff against main = %q, want only the branch's own files %q", got, tc.diff)
			}
		})
	}
}

// SyncOnMain on a hand-built history: m0 holds a.txt "a" and b.txt "b", the
// card's c1 adds own.txt "own" on m0, main's m1 writes a.txt "a2", and the
// start s merges the two. An agent reset behind s to c1 holds a tree that
// lacks a2; the synced tree is s's main content plus the agent's own
// change, one line against m1. Without the sync the tree is 3 lines off m1
// (own +1, a -1 +1), a revert that fits any bound of 100 unseen. A HEAD that
// shares no history with main is refused; one git cannot read passes its
// tree through.
func TestSyncOnMainRestoresMainsContentAFalseSyncDiscarded(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	write := func(dir, name, body string) { os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644) }
	own := func(dir string) { write(dir, "own.txt", "own\n") }
	a2 := func(dir string) { write(dir, "a.txt", "a2\n") }
	for _, tc := range []struct {
		name       string
		task, main func(dir string) // the card's c1 on m0, main's m1 on m0
		// head is the agent's HEAD: c1 (""), the start, an orphan root
		// commit of c1's tree, or a commit git does not hold
		head     string
		mainPast bool     // main's m2 writes b.txt "b2" past the start
		files    string   // the tree's files; "" = refused, or untouched (head "unknown")
		lines    int      // the tree's changed lines against m1
		refused  []string // what the refusal names: the state and the action
	}{
		{name: "reset behind the start", task: own, main: a2, files: "a.txt=a2 b.txt=b own.txt=own", lines: 1},
		{name: "HEAD on the start", task: own, main: a2, head: "start", files: "a.txt=a2 b.txt=b own.txt=own", lines: 1},
		{name: "main moved past the start", task: own, main: a2, mainPast: true, files: "a.txt=a2 b.txt=b own.txt=own", lines: 1},
		{name: "the card's own deletion", main: a2, task: func(dir string) {
			own(dir)
			os.Remove(filepath.Join(dir, "b.txt"))
		}, files: "a.txt=a2 own.txt=own", lines: 2},
		{name: "main's commits conflict with the card's", task: own, main: func(dir string) {
			a2(dir)
			write(dir, "own.txt", "theirs\n")
		}, refused: []string{"your branch and main both change some of the same files", "run `git merge origin/main`"}},
		{name: "an orphan HEAD", task: own, main: a2, head: "orphan", refused: []string{"your branch shares no history with main", "run `git reset --soft "}},
		{name: "a HEAD git cannot read", task: own, main: a2, head: "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			wipRun(t, "init", "-q", "-b", "main", dir)
			write(dir, "a.txt", "a\n")
			write(dir, "b.txt", "b\n")
			wipCommit(t, dir, "m0")
			wipRun(t, "-C", dir, "checkout", "-q", "-b", "task")
			tc.task(dir)
			c1 := wipCommit(t, dir, "the card's work")
			wipRun(t, "-C", dir, "checkout", "-q", "main")
			tc.main(dir)
			m1 := wipCommit(t, dir, "main moves on")
			wipRun(t, "-C", dir, "checkout", "-q", "task")
			wipRun(t, "-C", dir, "-c", "user.name=test", "-c", "user.email=test@test", "merge", "-q", "--no-edit", "-X", "ours", "main")
			s := wipRun(t, "-C", dir, "rev-parse", "HEAD")
			mainHead := m1
			if tc.mainPast {
				wipRun(t, "-C", dir, "checkout", "-q", "main")
				write(dir, "b.txt", "b2\n")
				mainHead = wipCommit(t, dir, "main moves past the start")
			}
			agent, tree := c1, wipRun(t, "-C", dir, "rev-parse", c1+"^{tree}")
			switch tc.head {
			case "start":
				agent, tree = s, wipRun(t, "-C", dir, "rev-parse", s+"^{tree}")
			case "orphan":
				agent = wipRun(t, "-C", dir, "-c", "user.name=test", "-c", "user.email=test@test", "commit-tree", tree, "-m", "orphaned")
			case "unknown":
				agent = strings.Repeat("0", 40)
			}

			got, err := SyncOnMain(wipGit{}, dir, ReadMainBases(wipGit{}, dir, s, mainHead, agent), s, agent, tree)
			if tc.refused != nil {
				if !errors.Is(err, ErrPushRefused) || len(err.Error()) > 300 || !strings.Contains(err.Error(), tc.refused[0]) || !strings.Contains(err.Error(), tc.refused[1]) {
					t.Fatalf("SyncOnMain = %q, %v (%d bytes); want the refusal naming %q within 300 bytes", got, err, len(fmt.Sprint(err)), tc.refused)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if (tc.head == "start" || tc.head == "unknown") && got != tree {
				t.Fatalf("SyncOnMain = %s, want the tree %s untouched", got, tree)
			}
			if tc.files == "" {
				return
			}
			var files []string
			for _, name := range strings.Split(wipRun(t, "-C", dir, "ls-tree", "--name-only", got), "\n") {
				files = append(files, name+"="+wipRun(t, "-C", dir, "cat-file", "-p", got+":"+name))
			}
			if strings.Join(files, " ") != tc.files {
				t.Fatalf("the synced tree's files = %q, want %q", strings.Join(files, " "), tc.files)
			}
			if n, err := ChangedLines(wipGit{}, dir, m1, got); err != nil || n != tc.lines {
				t.Fatalf("the synced tree's lines against main's m1 = %d (%v), want %d", n, err, tc.lines)
			}
		})
	}
}

// moveFixture is the 100-line a/x.go the move tests start from, and what a
// move to b/x.go writes there: the file with one line changed.
func moveFixture() (base, moved func(dir string)) {
	var body strings.Builder
	for i := range 100 {
		fmt.Fprintf(&body, "line %d\n", i+1)
	}
	write := func(dir, name, text string) {
		os.MkdirAll(filepath.Join(dir, filepath.Dir(name)), 0o755)
		os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644)
	}
	return func(dir string) { write(dir, "a/x.go", body.String()) },
		func(dir string) {
			os.Remove(filepath.Join(dir, "a", "x.go"))
			write(dir, "b/x.go", strings.Replace(body.String(), "line 50\n", "line fifty\n", 1))
		}
}

// The push rule bills a move by its changed lines as the worker's
// checkpoint counts it, whatever the repository's diff.renames says: the
// move with one line changed is 2 lines, not the 200 of a deleted and an
// added file.
func TestChangedLinesCountsAMoveAsTheCheckpointDoes(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	wipRun(t, "init", "-q", "-b", "main", dir)
	wipRun(t, "-C", dir, "config", "diff.renames", "false")
	base, moved := moveFixture()
	base(dir)
	from := wipCommit(t, dir, "base")
	moved(dir)
	to := wipCommit(t, dir, "move")
	if n, err := ChangedLines(wipGit{}, dir, from, to); err != nil || n != 2 {
		t.Fatalf("ChangedLines = %d (%v), want the move's 2 changed lines", n, err)
	}
}

// wipServe is the pod's half of the interim push for the tests: it
// answers POST /wip as the worker does — one WIP commit of the worker's
// own shape on the session's start, built in the seed repo by the next
// queued edit, shipped as a real bundle with the commit named in the
// Wip-Commit header — POST /message as the message endpoint does, and
// every other route with status. wipStatus answers /wip with that status
// instead, and hang holds each /wip ask. It records each ask's bearer and
// time, each answer's commit, the task branch's tip as each ask arrived, the
// text of each /message, and the first error a shipped answer met; order
// notes each /wip ask, /message and check-in conversation call as they
// arrive, so a test can pin their interleaving. ship, when set, replaces
// the WIP commit and bundle the fake would build: it answers the commit
// to name in the Wip-Commit header and the body to answer with, so a
// test can ship a commit that does not descend from the start, a forged
// author and message, or a body that is no bundle.
type wipServe struct {
	mu        sync.Mutex
	status    int
	wipStatus int
	wipBody   string
	msgBody   string
	redirect  string
	hang      time.Duration
	// base is the session's start, seed the work repo the WIP commits
	// are built in, fork the bare fork the interim pushes land on, and
	// dir where the bundles are written
	base, seed, fork, dir  string
	edits                  []func(dir string)
	wipAuth, commits, tips []string
	asked                  []time.Time
	msgs                   []string
	err                    error
	order                  *wipOrder
	ship                   func(i int, tree string) (string, []byte, error)
	// hub answers the task branch's head on the Forgejo API
	hub *forgejoHub
	// arrived counts the /wip asks as they arrive. hold, when set, sees each
	// before the fake's lock, with the ask's number: it may block the ask,
	// and a status it answers replaces the ask's answer
	arrived atomic.Int32
	hold    func(i int) int
	// ended: the agent's run is over, and the ask a commit starts is held
	// back, as the worker holds it
	ended bool
	// after, when set, sees each shipped WIP's number once it is staged,
	// outside the fake's lock and before its answer goes out: it may block
	// the answer
	after func(i int)
}

func (s *wipServe) start(t *testing.T, r *Runner) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		held := 0
		if req.URL.Path == "/wip" {
			if i := int(s.arrived.Add(1) - 1); s.hold != nil {
				held = s.hold(i)
			}
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if req.URL.Path == "/message" {
			var in struct {
				Text string `json:"text"`
			}
			b, _ := io.ReadAll(req.Body)
			json.Unmarshal(b, &in)
			s.msgs = append(s.msgs, in.Text)
			if s.order != nil {
				s.order.add("message")
			}
			w.WriteHeader(s.status)
			io.WriteString(w, s.msgBody)
			return
		}
		if req.URL.Path != "/wip" {
			if req.URL.Path == "/push" && s.order != nil {
				s.order.add("push")
			}
			w.WriteHeader(s.status)
			return
		}
		if s.order != nil {
			s.order.add("wip")
		}
		s.wipAuth = append(s.wipAuth, req.Header.Get("Authorization"))
		s.asked = append(s.asked, time.Now())
		if held != 0 {
			w.WriteHeader(held)
			io.WriteString(w, "held back")
			return
		}
		if s.ended && req.URL.RawQuery == WipOnCommit {
			w.WriteHeader(http.StatusServiceUnavailable)
			io.WriteString(w, "the agent's run is over: the end push takes its work")
			return
		}
		if s.hang > 0 {
			time.Sleep(s.hang)
		}
		if s.redirect != "" {
			http.Redirect(w, req, s.redirect, http.StatusFound)
			return
		}
		if s.wipStatus != 0 {
			w.WriteHeader(s.wipStatus)
			io.WriteString(w, s.wipBody)
			return
		}
		i := len(s.commits)
		if i >= len(s.edits) {
			w.WriteHeader(http.StatusNoContent) // the tree equals the start's
			return
		}
		// the task branch's tip as this ask arrives: the pushes before it
		// have landed
		tip, err := wipGitRun(s.fork, nil, "rev-parse", "--verify", "--quiet", "refs/heads/factory/t2")
		if err != nil {
			tip = ""
		}
		s.tips = append(s.tips, strings.TrimSpace(tip))
		s.edits[i](s.seed)
		if _, err := wipGitRun(s.seed, nil, "add", "-A"); s.err == nil {
			s.err = err
		}
		tree, err := wipGitRun(s.seed, nil, "write-tree")
		if s.err == nil {
			s.err = err
		}
		commit, body := "", []byte(nil)
		if s.ship != nil {
			commit, body, err = s.ship(i, tree)
			if s.err == nil {
				s.err = err
			}
		} else {
			worker := []string{"GIT_AUTHOR_NAME=factory-agent", "GIT_AUTHOR_EMAIL=factory-agent@factory.local",
				"GIT_COMMITTER_NAME=factory-agent", "GIT_COMMITTER_EMAIL=factory-agent@factory.local"}
			commit, err = wipGitRun(s.seed, worker, "commit-tree", tree, "-p", s.base, "-m", "work in progress")
			if s.err == nil {
				s.err = err
			}
			if _, err := wipGitRun(s.seed, nil, "update-ref", "refs/heads/wip", commit); s.err == nil {
				s.err = err
			}
			bundle := filepath.Join(s.dir, fmt.Sprintf("wip-%d.bundle", i))
			if _, err := wipGitRun(s.seed, nil, "bundle", "create", bundle, s.base+"..refs/heads/wip"); s.err == nil {
				s.err = err
			}
			body, err = os.ReadFile(bundle)
			if s.err == nil {
				s.err = err
			}
		}
		if s.err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		s.commits = append(s.commits, commit)
		if s.after != nil {
			i := len(s.commits) - 1
			s.mu.Unlock()
			s.after(i)
			s.mu.Lock()
		}
		w.Header().Set(wipCommitHeader, commit)
		w.WriteHeader(http.StatusOK)
		w.Write(body)
	}))
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	r.workerPort, _ = strconv.Atoi(port)
}

// wipRig seeds the two repositories the interim push touches — the
// task's, with main at the base, and the bot's fork, with the task
// branch at the base — points the runner's git at them, and answers the
// pod's endpoints from the seed repo: the session starts at the base
// commit, and each /wip ask ships the next queued edit as the worker's
// WIP shape.
func wipRig(t *testing.T, base func(dir string), edits ...func(dir string)) (*Runner, *fakeObjectStore, *wipServe) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	gitDir := t.TempDir()
	seed := filepath.Join(gitDir, "seed")
	wipRun(t, "init", "-q", "-b", "main", seed)
	os.WriteFile(filepath.Join(seed, "README.md"), []byte("seed\n"), 0o644)
	if base != nil {
		base(seed)
	}
	baseSHA := wipCommit(t, seed, "base")
	up, fork := filepath.Join(gitDir, "sf", "repo.git"), filepath.Join(gitDir, "factory-agent", "repo.git")
	wipRun(t, "init", "-q", "--bare", up)
	wipRun(t, "init", "-q", "--bare", fork)
	wipRun(t, "-C", seed, "push", "-q", up, baseSHA+":refs/heads/main")
	wipRun(t, "-C", seed, "push", "-q", fork, baseSHA+":refs/heads/factory/t2")

	task := supervisedTask("t2")
	task.SHA = baseSHA
	objects := &fakeObjectStore{}
	runner, hub, _ := newTestRunner(t, task, newFakeKube(), objects)
	runner.cfg.GitBaseURL = gitDir
	serve := &wipServe{status: http.StatusNoContent, base: baseSHA, seed: seed, fork: fork, dir: t.TempDir(), edits: edits, order: &wipOrder{}, hub: hub}
	serve.start(t, runner)
	return runner, objects, serve
}

// wipOrder notes one run's interleaving: each /wip ask, each /message
// and each check-in conversation call, in the order they arrived.
type wipOrder struct {
	mu sync.Mutex
	ev []string
}

func (o *wipOrder) add(ev string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.ev = append(o.ev, ev)
}

func (o *wipOrder) all() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.ev)
}

// wipChat is the check-in's model for the interim push's tests: it
// answers in order, records each call's input — the ask as the check-in
// read it — and notes each conversation call in the shared order.
type wipChat struct {
	answers []CheckinResponse
	order   *wipOrder
	mu      sync.Mutex
	calls   int
	inputs  []string
}

func (c *wipChat) Call(_ context.Context, _, _ string, in CheckinRequest) (CheckinResponse, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.calls >= len(c.answers) {
		return CheckinResponse{}, errors.New("no scripted answer left")
	}
	ans := c.answers[c.calls]
	c.calls++
	c.inputs = append(c.inputs, in.Input)
	if c.order != nil {
		c.order.add("checkin")
	}
	return ans, nil
}

// wipContinue is the check-in answer that lets the session run on
// without posting a message of its own.
var wipContinue = CheckinResponse{Text: `{"decision":"continue","reason":"the work goes on"}`}

// wipSteps counts the steps named step on the task's timeline.
func wipSteps(t *testing.T, objects *fakeObjectStore, taskID, step string) int {
	t.Helper()
	b, _ := objects.Get(context.Background(), "sessions/"+taskID+"/timeline.jsonl")
	n := 0
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["step"] == step {
			n++
		}
	}
	return n
}

// wipGoOn is the check-in answer that keeps the session running, one per
// expected check-in.
var wipGoOn = CheckinResponse{Text: `{"decision":"continue","guidance":"go on"}`}

// Every check-in ships the session's work in progress: factoryd asks
// the pod's /wip with the session's bearer, and pushes the shipped WIP
// — the worker's own commit on the session's start, its objects as a
// bundle — as factoryd's own commit built from the shipped tree, to the
// task branch, each push replacing the tip with the newest tree, so the
// branch holds exactly one commit past the start after two check-ins,
// and the ask that follows sees the push before it landed; exactly one
// ask precedes each check-in.
func TestInterimPushReplacesTheTaskBranchTipAtEachCheckin(t *testing.T) {
	runner, objects, serve := wipRig(t, nil,
		func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644) },
		func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\ntwo\n"), 0o644) })
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue, wipContinue}}
	runner.Checkin = chat

	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+commands(24, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
	if err != nil || res.Outcome != OutcomePushed || chat.calls != 2 {
		t.Fatalf("result = (%+v, %v) after %d conversations, want the session's own pushed end after two check-ins", res, err, chat.calls)
	}
	serve.mu.Lock()
	defer serve.mu.Unlock()
	if serve.err != nil {
		t.Fatalf("the pod's answers broke: %v", serve.err)
	}
	if order := serve.order.all(); !slices.Equal(order, []string{"wip", "checkin", "wip", "checkin"}) {
		t.Fatalf("the run's order = %q, want exactly one ask before each check-in", order)
	}
	if len(serve.commits) != 2 || len(serve.wipAuth) != 2 {
		t.Fatalf("the pod shipped %d WIPs under %d asks, want one ask and one WIP per check-in", len(serve.commits), len(serve.wipAuth))
	}
	if serve.wipAuth[0] != serve.wipAuth[1] || !strings.HasPrefix(serve.wipAuth[0], "Bearer ") || len(serve.wipAuth[0]) < 26 {
		t.Fatalf("/wip bearers = %q, want the session's bearer on both asks", serve.wipAuth)
	}
	for _, c := range serve.commits {
		if got, _ := wipGitRun(serve.seed, nil, "rev-list", "--parents", "-n", "1", c); got != c+" "+serve.base {
			t.Fatalf("WIP %s parents = %q, want the worker's own shape on the start", c, got)
		}
	}
	if serve.tips[0] != serve.base {
		t.Fatalf("task branch tip as the first ask arrived = %q, want the base", serve.tips[0])
	}
	// the landed heads are factoryd's own commits — the shipped tree, the
	// start as the only parent, the factory's identity and message — never
	// the commits the sandbox made
	first := serve.tips[1]
	tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2")
	if first == serve.commits[0] || tip == serve.commits[1] {
		t.Fatalf("landed heads = %s, %s; want factoryd's own commits, not the shipped WIPs %s, %s", first, tip, serve.commits[0], serve.commits[1])
	}
	for i, c := range []string{first, tip} {
		if got, _ := wipGitRun(serve.fork, nil, "rev-list", "--parents", "-n", "1", c); got != c+" "+serve.base {
			t.Fatalf("the landed head's parents = %q, want the start alone as its parent", got)
		}
		shipped, _ := wipGitRun(serve.seed, nil, "rev-parse", serve.commits[i]+"^{tree}")
		if got, _ := wipGitRun(serve.fork, nil, "rev-parse", c+"^{tree}"); got != shipped {
			t.Fatalf("the landed head's tree = %s, want the shipped WIP's tree %s", got, shipped)
		}
		if got, _ := wipGitRun(serve.fork, nil, "log", "-1", "--format=%an <%ae>", c); got != "factory-agent <factory-agent@factory.local>" {
			t.Fatalf("the landed head's author = %q, want the factory's own identity", got)
		}
		if got, _ := wipGitRun(serve.fork, nil, "log", "-1", "--format=%s", c); got != "factory task t2: work in progress [skip ci]" {
			t.Fatalf("the landed head's subject = %q, want the interim push's own message", got)
		}
	}
	if n := wipSteps(t, objects, "t2", "wip_pushed"); n != 2 {
		t.Fatalf("wip_pushed steps = %d, want one per landed push", n)
	}
	if step := timelineStep(t, objects, "t2", "wip_pushed"); step["commit"] != tip {
		t.Fatalf("the wip_pushed step = %v, want the landed head %s", step, tip)
	}
	if got := wipRun(t, "-C", serve.fork, "rev-list", "--count", serve.base+".."+tip); got != "1" {
		t.Fatalf("commits past the start = %s, want the one WIP: each push replaces the tip", got)
	}
	if got := wipRun(t, "-C", serve.fork, "diff", "--shortstat", serve.base, tip); !strings.Contains(got, "1 file changed, 2 insertions(+)") {
		t.Fatalf("the WIP's diff against the start = %q, want b.txt's two lines", got)
	}
	if strings.Contains(string(objGet(objects, "sessions/t2/timeline.jsonl")), "wip_push_failed") {
		t.Fatalf("timeline = %s, want no failed interim push", objGet(objects, "sessions/t2/timeline.jsonl"))
	}

}

// The interim push runs the pushes' rule set on the diff start..WIP: a
// WIP that changes the workflow directory is refused — the refusal
// names the directory and the action — and nothing is pushed, the
// branch holds the start alone. The refusal is the interim push's own
// to tolerate: it is logged and recorded, and the check-in runs on.
func TestInterimPushRefusesAWorkflowDirChangeAndRunsOn(t *testing.T) {
	ci := func(body string) func(dir string) {
		return func(dir string) {
			os.MkdirAll(filepath.Join(dir, ".forgejo", "workflows"), 0o755)
			os.WriteFile(filepath.Join(dir, ".forgejo", "workflows", "ci.yml"), []byte(body), 0o644)
		}
	}
	runner, objects, serve := wipRig(t, ci("gate: true\n"), ci("gate: false\n"))
	chat := &scriptedChat{answers: []CheckinResponse{wipGoOn}}
	runner.Checkin = chat
	var logs bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logs)

	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
	if err != nil || res.Outcome != OutcomePushed || chat.calls != 1 {
		t.Fatalf("result = (%+v, %v) after %d conversations, want the session's own end after the check-in ran on", res, err, chat.calls)
	}
	serve.mu.Lock()
	defer serve.mu.Unlock()
	if len(serve.commits) != 1 {
		t.Fatalf("the pod shipped %d WIPs, want the one refused", len(serve.commits))
	}
	refusal := fmt.Sprintf("refusing to push: .forgejo/ differs from the base (%s): revert the workflow directory change", serve.base)
	for _, want := range []string{"interim push", ".forgejo/", "differ", "revert the workflow directory change"} {
		if !strings.Contains(logs.String(), want) {
			t.Fatalf("the refusal's log misses %q:\n%s", want, logs.String())
		}
	}
	step := timelineStep(t, objects, "t2", "wip_push_failed")
	if !strings.Contains(fmt.Sprint(step["error"]), refusal) {
		t.Fatalf("the wip_push_failed step = %v, want the rule's refusal", step)
	}
	if tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2"); tip != serve.base {
		t.Fatalf("task branch = %s, want the start alone: the WIP was refused", tip)
	}
}

// A pod that answers the ask with a failure, or hangs past the ask's
// bound, costs the interim push alone: the failure is logged and
// recorded, the branch keeps the start, and the check-in runs on.
func TestInterimPushToleratesAPodThatFailsOrHangs(t *testing.T) {
	for _, tc := range []struct {
		name  string
		serve func(*wipServe)
		want  string
	}{
		{name: "answered-5xx", serve: func(s *wipServe) { s.wipStatus = http.StatusBadGateway }, want: "502"},
		{name: "hung-past-the-ask", serve: func(s *wipServe) { s.hang = 300 * time.Millisecond }, want: "context deadline exceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			old := wipAskTimeout
			wipAskTimeout = 100 * time.Millisecond
			t.Cleanup(func() { wipAskTimeout = old })
			runner, objects, serve := wipRig(t, nil, func(dir string) {
				os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
			})
			tc.serve(serve)
			chat := &scriptedChat{answers: []CheckinResponse{wipGoOn}}
			runner.Checkin = chat
			var logs bytes.Buffer
			defer log.SetOutput(log.Writer())
			log.SetOutput(&logs)

			res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
				commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
			if err != nil || res.Outcome != OutcomePushed || chat.calls != 1 {
				t.Fatalf("result = (%+v, %v) after %d conversations, want the session's own end after the check-in ran on", res, err, chat.calls)
			}
			if !strings.Contains(logs.String(), "interim push") || !strings.Contains(logs.String(), tc.want) {
				t.Fatalf("the failure's log misses the interim push and %q:\n%s", tc.want, logs.String())
			}
			if step := timelineStep(t, objects, "t2", "wip_push_failed"); step == nil || step["at"] != "ask" {
				t.Fatalf("the wip_push_failed step = %v, want the ask's failure", step)
			}
			if tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2"); tip != serve.base {
				t.Fatalf("task branch = %s, want the start alone: nothing was pushed", tip)
			}
		})
	}
}

// The shipped body is verified as a bundle before anything is taken from
// it: a body that is no bundle — whatever its header says it ships — is
// refused, nothing is fetched from it, nothing is pushed, and the
// refusal is no message to the agent: the sandbox's answer is not the
// agent's to fix.
func TestInterimPushRefusesABodyThatIsNoBundle(t *testing.T) {
	runner, objects, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	serve.ship = func(i int, tree string) (string, []byte, error) {
		// a gitdir file pointing at a repository on the test's disk whose
		// wip ref descends from the base: taken as a local repository it
		// would push a commit the sandbox never shipped
		commit, err := wipGitRun(serve.seed, ruleIdentity, "commit-tree", tree, "-p", serve.base, "-m", "unshipped")
		if err != nil {
			return "", nil, err
		}
		if _, err := wipGitRun(serve.seed, nil, "update-ref", "refs/heads/wip", commit); err != nil {
			return "", nil, err
		}
		return commit, []byte("gitdir: " + filepath.Join(serve.seed, ".git") + "\n"), nil
	}
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	runner.Checkin = chat

	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
	if err != nil || res.Outcome != OutcomePushed || chat.calls != 1 {
		t.Fatalf("result = (%+v, %v) after %d conversations, want the session's own end after the check-in ran on", res, err, chat.calls)
	}
	serve.mu.Lock()
	defer serve.mu.Unlock()
	if len(serve.commits) != 1 || len(serve.wipAuth) != 1 {
		t.Fatalf("the pod shipped %d WIPs under %d asks, want the one refused under one ask", len(serve.commits), len(serve.wipAuth))
	}
	if len(serve.msgs) != 0 {
		t.Fatalf("the pod was messaged %q, want no message: a broken body is no refusal the agent can act on", serve.msgs)
	}
	step := timelineStep(t, objects, "t2", "wip_push_failed")
	if !strings.Contains(fmt.Sprint(step["error"]), "the shipped body is no bundle") {
		t.Fatalf("the wip_push_failed step = %v, want the no-bundle refusal", step)
	}
	if n := wipSteps(t, objects, "t2", "wip_pushed"); n != 0 {
		t.Fatalf("wip_pushed steps = %d, want none: nothing was pushed", n)
	}
	if tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2"); tip != serve.base {
		t.Fatalf("task branch = %s, want the start alone: the body was refused", tip)
	}
}

// A malformed object inside a well-formed bundle is refused by the
// strict index: a commit with a bad author date and a tree that holds a
// .git entry never reach the push. The branch holds the start and
// nothing reaches the agent.
func TestInterimPushRefusesAMalformedObject(t *testing.T) {
	hashObject := func(t *testing.T, seed, typ string, raw []byte) string {
		t.Helper()
		cmd := exec.Command("git", "-C", seed, "hash-object", "-t", typ, "-w", "--literally", "--stdin")
		cmd.Stdin = bytes.NewReader(raw)
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	for name, build := range map[string]func(t *testing.T, seed, base, tree string) string{
		"bad-author-date": func(t *testing.T, seed, base, tree string) string {
			return hashObject(t, seed, "commit", []byte("tree "+tree+"\nparent "+base+"\nauthor a <a@a.example> not-a-date +0000\ncommitter a <a@a.example> 1700000000 +0000\n\nwip\n"))
		},
		"dot-git-tree-entry": func(t *testing.T, seed, base, tree string) string {
			blob := hashObject(t, seed, "blob", []byte("x\n"))
			id, _ := hex.DecodeString(blob)
			bad := hashObject(t, seed, "tree", append([]byte("100644 .git\x00"), id...))
			return hashObject(t, seed, "commit", []byte("tree "+bad+"\nparent "+base+"\nauthor a <a@a.example> 1700000000 +0000\ncommitter a <a@a.example> 1700000000 +0000\n\nwip\n"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			runner, objects, serve := wipRig(t, nil, func(dir string) {
				os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
			})
			serve.ship = func(i int, tree string) (string, []byte, error) {
				bad := build(t, serve.seed, serve.base, tree)
				if _, err := wipGitRun(serve.seed, nil, "update-ref", "refs/heads/wip", bad); err != nil {
					return "", nil, err
				}
				bundle := filepath.Join(serve.dir, "bad.bundle")
				if _, err := wipGitRun(serve.seed, nil, "bundle", "create", bundle, serve.base+"..refs/heads/wip"); err != nil {
					return "", nil, err
				}
				b, err := os.ReadFile(bundle)
				return bad, b, err
			}
			chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
			runner.Checkin = chat

			res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
				commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
			if err != nil || res.Outcome != OutcomePushed || chat.calls != 1 {
				t.Fatalf("result = (%+v, %v) after %d conversations, want the session's own end after the check-in ran on", res, err, chat.calls)
			}
			serve.mu.Lock()
			defer serve.mu.Unlock()
			if step := timelineStep(t, objects, "t2", "wip_push_failed"); !strings.Contains(fmt.Sprint(step["error"]), "index the shipped bundle") {
				t.Fatalf("the wip_push_failed step = %v, want the strict index's refusal", step)
			}
			if n := wipSteps(t, objects, "t2", "wip_pushed"); n != 0 {
				t.Fatalf("wip_pushed steps = %d, want none: the malformed object was refused", n)
			}
			if len(serve.msgs) != 0 {
				t.Fatalf("the pod was messaged %q, want no message", serve.msgs)
			}
			if tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2"); tip != serve.base {
				t.Fatalf("task branch = %s, want the start alone", tip)
			}
		})
	}
}

// bombBundle is a bundle a few KiB long whose one delta copies a 16 MiB
// zero blob copies times: the pack index inflates copies*16 MiB from it.
func bombBundle(t *testing.T, copies int) (string, []byte) {
	t.Helper()
	const size = 0xFFFFFF
	objHeader := func(typ, n int) []byte {
		b := []byte{byte(typ<<4 | n&0x0F)}
		for n >>= 4; n > 0; n >>= 7 {
			b[len(b)-1] |= 0x80
			b = append(b, byte(n&0x7F))
		}
		return b
	}
	varint := func(n int) []byte {
		var b []byte
		for {
			c := byte(n & 0x7F)
			if n >>= 7; n == 0 {
				return append(b, c)
			}
			b = append(b, c|0x80)
		}
	}
	deflate := func(b []byte) []byte {
		var buf bytes.Buffer
		w, _ := zlib.NewWriterLevel(&buf, zlib.BestCompression)
		w.Write(b)
		w.Close()
		return buf.Bytes()
	}
	zeros := make([]byte, size)
	pack := append([]byte("PACK"), 0, 0, 0, 2, 0, 0, 0, 2)
	baseOff := len(pack)
	pack = append(append(pack, objHeader(3, size)...), deflate(zeros)...)
	delta := append(varint(size), varint(size*copies)...)
	for range copies {
		delta = append(delta, 0xF0, 0xFF, 0xFF, 0xFF)
	}
	deltaOff := len(pack)
	back := deltaOff - baseOff
	ofs := []byte{byte(back & 0x7F)}
	for back >>= 7; back > 0; back >>= 7 {
		back--
		ofs = append([]byte{0x80 | byte(back&0x7F)}, ofs...)
	}
	pack = append(append(append(pack, objHeader(6, len(delta))...), ofs...), deflate(delta)...)
	sum := sha1.Sum(pack)
	pack = append(pack, sum[:]...)
	blob := sha1.Sum(append([]byte(fmt.Sprintf("blob %d\x00", size)), zeros...))
	id := hex.EncodeToString(blob[:])
	return id, append([]byte("# v2 git bundle\n"+id+" refs/heads/wip\n\n"), pack...)
}

// A bundle a few KiB long that inflates to hundreds of MiB is refused by
// the memory cap on git: 32 copies is the 512 MiB bomb, 21 copies the
// 336 MiB one that fit the old 384 MiB cap. Git dies on its allocation.
func TestInterimPushRefusesAZipBomb(t *testing.T) {
	for _, copies := range []int{32, 21} {
		t.Run(fmt.Sprint(copies, "-copies"), func(t *testing.T) {
			runner, objects, serve := wipRig(t, nil, func(dir string) {
				os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
			})
			id, bomb := bombBundle(t, copies)
			if len(bomb) > 32<<10 {
				t.Fatalf("the bomb is %d bytes, want a few KiB", len(bomb))
			}
			serve.ship = func(i int, tree string) (string, []byte, error) { return id, bomb, nil }
			chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
			runner.Checkin = chat

			res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
				commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
			if err != nil || res.Outcome != OutcomePushed || chat.calls != 1 {
				t.Fatalf("result = (%+v, %v) after %d conversations, want the check-in to run on", res, err, chat.calls)
			}
			step := timelineStep(t, objects, "t2", "wip_push_failed")
			if text := fmt.Sprint(step["error"]); !strings.Contains(text, "index the shipped bundle") || !strings.Contains(text, "memory") {
				t.Fatalf("the wip_push_failed step = %v, want git's allocation failure at the index", step)
			}
			if tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2"); tip != serve.base {
				t.Fatalf("task branch = %s, want the start alone", tip)
			}
		})
	}
}

// gitSpy puts a git on PATH that notes each call's subcommand, and
// answers the file the notes go to.
func gitSpy(t *testing.T) string {
	t.Helper()
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, calls := t.TempDir(), filepath.Join(t.TempDir(), "calls")
	os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho \"$1\" >> '"+calls+"'\nexec '"+realGit+"' \"$@\"\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	return calls
}

// seedGit runs git in dir with stdin and answers its trimmed output.
func seedGit(dir, stdin string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// shipsTree makes the fake pod ship a WIP commit on the start whose tree
// build makes in the seed repository from objects alone: no file reaches
// the disk, so the work of a test is the size of its objects. The commit
// and its bundle are built here, before the session, so the ask's bound
// (wipAskTimeout) times the pod's answer alone, never git's work on a wide
// tree, which takes tens of seconds on a loaded CI runner.
func (s *wipServe) shipsTree(t *testing.T, build func(seed string) (string, error)) {
	t.Helper()
	git := func(env []string, args ...string) string {
		t.Helper()
		out, err := wipGitRun(s.seed, env, args...)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	tree, err := build(s.seed)
	if err != nil {
		t.Fatal(err)
	}
	commit := git(ruleIdentity, "commit-tree", tree, "-p", s.base, "-m", "wip")
	git(nil, "update-ref", "refs/heads/wip", commit)
	file := filepath.Join(s.dir, "tree.bundle")
	git(nil, "bundle", "create", file, s.base+"..refs/heads/wip")
	body, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	s.ship = func(int, string) (string, []byte, error) { return commit, body, nil }
}

// Work too large for any card is refused before any diff or listing reads
// it: a 16 MiB file of newlines (a 16 KB bundle that FitBound's diff
// inflates to 700 MiB), a directory of 100,000 entries (a tree object over
// the tree bound), 60,000 files in small directories (over the file bound
// of the whole tree), and one 7 MiB blob under ten names (over the blob
// bound of the whole tree). The trees are built from objects before the
// session, so no test waits on the disk and no ask waits on the build. The
// failing step is the size check, and git never ran diff or read-tree on
// it.
func TestInterimPushRefusesTooLargeWorkBeforeReadingIt(t *testing.T) {
	for name, tree := range map[string]func(seed string) (string, error){
		"file-of-newlines": func(seed string) (string, error) {
			blob, err := seedGit(seed, strings.Repeat("\n", 16<<20), "hash-object", "-w", "--stdin")
			if err != nil {
				return "", err
			}
			return seedGit(seed, "100644 blob "+blob+"\tnl.txt\n", "mktree")
		},
		"many-files": func(seed string) (string, error) {
			empty, err := seedGit(seed, "", "hash-object", "-w", "--stdin")
			if err != nil {
				return "", err
			}
			var top strings.Builder
			for d := range 60 {
				var dir strings.Builder
				for i := range 1000 {
					fmt.Fprintf(&dir, "100644 blob %s\tf%04d\n", empty, i)
				}
				id, err := seedGit(seed, dir.String(), "mktree")
				if err != nil {
					return "", err
				}
				fmt.Fprintf(&top, "040000 tree %s\td%02d\n", id, d)
			}
			return seedGit(seed, top.String(), "mktree")
		},
		"ten-copies-of-a-blob": func(seed string) (string, error) {
			blob, err := seedGit(seed, string(make([]byte, 7<<20)), "hash-object", "-w", "--stdin")
			if err != nil {
				return "", err
			}
			var top strings.Builder
			for i := range 10 {
				fmt.Fprintf(&top, "100644 blob %s\tcopy%d.bin\n", blob, i)
			}
			return seedGit(seed, top.String(), "mktree")
		},
		"tree-bound-alone": func(seed string) (string, error) {
			// 40,000 entries with 40-character names: a 2.7 MB tree, over the tree
			// bound and under every other bound
			empty, err := seedGit(seed, "", "hash-object", "-w", "--stdin")
			if err != nil {
				return "", err
			}
			var dir strings.Builder
			for i := range 40000 {
				fmt.Fprintf(&dir, "100644 blob %s\t%040d\n", empty, i)
			}
			id, err := seedGit(seed, dir.String(), "mktree")
			if err != nil {
				return "", err
			}
			return seedGit(seed, "040000 tree "+id+"\twide\n", "mktree")
		},
		"wide-tree": func(seed string) (string, error) {
			empty, err := seedGit(seed, "", "hash-object", "-w", "--stdin")
			if err != nil {
				return "", err
			}
			var wide strings.Builder
			for i := range 100000 {
				fmt.Fprintf(&wide, "100644 blob %s\tf%06d\n", empty, i)
			}
			id, err := seedGit(seed, wide.String(), "mktree")
			if err != nil {
				return "", err
			}
			return seedGit(seed, "040000 tree "+id+"\twide\n", "mktree")
		},
	} {
		t.Run(name, func(t *testing.T) {
			runner, objects, serve := wipRig(t, nil, func(string) {})
			serve.shipsTree(t, tree)
			version := testPolicyVersion()
			version.Document.Risk.LargeLines = 1000
			runner.cfg.Policy = func() policy.Version { return version }
			runner.cfg.PolicyVersion = func(context.Context, int64) (policy.Version, bool, error) { return version, true, nil }
			calls := gitSpy(t)
			chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
			runner.Checkin = chat

			if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
				commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
				t.Fatal(err)
			}
			step := timelineStep(t, objects, "t2", "wip_push_failed")
			if !strings.Contains(fmt.Sprint(step["error"]), "the shipped work is too large") {
				t.Fatalf("the wip_push_failed step = %v, want the size refusal", step)
			}
			log, _ := os.ReadFile(calls)
			for _, sub := range []string{"diff", "read-tree"} {
				if slices.Contains(strings.Fields(string(log)), sub) {
					t.Fatalf("git ran %s on the oversized work: %s", sub, log)
				}
			}
			serve.mu.Lock()
			defer serve.mu.Unlock()
			if len(serve.msgs) != 0 {
				t.Fatalf("the pod was messaged %q, want no message: the end push has no size bound, so the agent is not at fault", serve.msgs)
			}
			if tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2"); tip != serve.base {
				t.Fatalf("task branch = %s, want the start alone", tip)
			}
		})
	}
}

// A large card still lands under the cap: 15 MiB of incompressible data in
// three files, each under the object bound.
func TestInterimPushLandsALargePack(t *testing.T) {
	runner, objects, serve := wipRig(t, nil, func(dir string) {
		for i := range 3 {
			big := make([]byte, 5<<20)
			rand.New(rand.NewSource(int64(i))).Read(big)
			os.WriteFile(filepath.Join(dir, fmt.Sprintf("big%d.bin", i)), big, 0o644)
		}
	})
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	runner.Checkin = chat

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	if n := wipSteps(t, objects, "t2", "wip_pushed"); n != 1 {
		t.Fatalf("wip_pushed steps = %d, want the large pack landed; timeline %s", n, objGet(objects, "sessions/t2/timeline.jsonl"))
	}
	if tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2"); tip == serve.base {
		t.Fatal("task branch is still the start")
	}
}

// One interim push handles its body at a time: the pod is asked first, and
// while another push holds the slot a second waits for its own bound, records
// a queue step and gives up without pushing; with the slot free it lands.
func TestInterimPushesDoNotOverlap(t *testing.T) {
	runner, objects, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	spec := sessionSpec{id: "s-1", startRef: serve.base, repo: Repo{Owner: "sf", Name: "repo"}, messageToken: "tok"}
	kube := runner.kube.(*fakeKube)
	kube.pods["ns/pod"] = &fakePod{ns: "ns", name: "pod", phase: "Running"}
	old := wipSlotWait
	wipSlotWait = 150 * time.Millisecond
	t.Cleanup(func() { wipSlotWait = old })
	interimSlot <- struct{}{}
	out := runner.interimPush(context.Background(), supervisedTask("t2"), spec, "ns", "pod", nil)
	<-interimSlot
	serve.mu.Lock()
	asked := len(serve.wipAuth)
	serve.mu.Unlock()
	if asked != 1 {
		t.Fatalf("the pod was asked %d times while the slot was held, want once: the ask comes before the slot", asked)
	}
	if want := (wipOutcome{unpushed: "another interim push held the slot for 150ms"}); !reflect.DeepEqual(out, want) {
		t.Fatalf("outcome %+v while the slot was held, want a push that waited and gave up with its reason %+v", out, want)
	}
	if step := timelineStep(t, objects, "t2", "wip_push_failed"); step["at"] != "queue" {
		t.Fatalf("the wip_push_failed step = %v, want the queue's", step)
	}
	if tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2"); tip != serve.base {
		t.Fatalf("task branch = %s, want the start alone: the waiting push gave up", tip)
	}
	serve.edits = append(serve.edits, func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("two\n"), 0o644) })
	if out := runner.interimPush(context.Background(), supervisedTask("t2"), spec, "ns", "pod", nil); out.head == "" {
		t.Fatalf("outcome %+v with the slot free, want the push landed; timeline %s", out, objGet(objects, "sessions/t2/timeline.jsonl"))
	}
}

// A pack that carries deltas indexes under the cap: with git's default
// threads, index-pack cannot map its resolver threads' stacks.
func TestInterimPushLandsAPackWithDeltas(t *testing.T) {
	var lines []string
	for i := range 3000 {
		lines = append(lines, fmt.Sprintf("line %d of a file the card edits in a few places", i))
	}
	text := strings.Join(lines, "\n") + "\n"
	runner, objects, serve := wipRig(t, func(dir string) {
		os.WriteFile(filepath.Join(dir, "data.txt"), []byte(text), 0o644)
	}, func(dir string) {
		os.WriteFile(filepath.Join(dir, "data.txt"), []byte(strings.Replace(text, "line 7 ", "edited 7 ", 1)), 0o644)
	})
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	runner.Checkin = chat

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	if n := wipSteps(t, objects, "t2", "wip_pushed"); n != 1 {
		t.Fatalf("wip_pushed steps = %d, want the delta pack landed; timeline %s", n, objGet(objects, "sessions/t2/timeline.jsonl"))
	}
}

// A task branch an earlier push left with a file past the cap does not
// drive factoryd's base fetch past it: the fetch dies in git, and the
// interim push fails.
func TestInterimPushBaseFetchRunsUnderTheCap(t *testing.T) {
	runner, objects, serve := wipRig(t, func(dir string) {
		f, err := os.Create(filepath.Join(dir, "huge.bin"))
		if err != nil {
			t.Fatal(err)
		}
		f.Truncate(300 << 20)
		f.Close()
	}, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	runner.Checkin = chat

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	step := timelineStep(t, objects, "t2", "wip_push_failed")
	if text := fmt.Sprint(step["error"]); !strings.Contains(text, "fetch the task branch") || !strings.Contains(text, "memory") {
		t.Fatalf("the wip_push_failed step = %v, want git's allocation failure in the base fetch", step)
	}
}

// The push carries a lease on the tip pushWip fetched: an end push that
// lands between the fetch and the push stays, and the interim push
// fails.
func TestInterimPushLosesTheLeaseToAnEndPush(t *testing.T) {
	runner, objects, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	end := wipRun(t, "-C", serve.seed, "-c", "user.name=t", "-c", "user.email=t@t", "commit-tree", wipRun(t, "-C", serve.seed, "rev-parse", "HEAD^{tree}"), "-p", serve.base, "-m", "end")
	wipRun(t, "-C", serve.seed, "push", "-q", serve.fork, end+":refs/heads/other")
	// a git that moves the fork's tip to the end push's commit as factoryd
	// builds its own commit, after the fetch and before the push
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\nif [ \"$1\" = commit-tree ] && [ \"${*#*Factory-Role}\" != \"$*\" ]; then '"+realGit+"' --git-dir='"+serve.fork+"' update-ref refs/heads/factory/t2 "+end+"; fi\nexec '"+realGit+"' \"$@\"\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	runner.Checkin = chat

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	if n := wipSteps(t, objects, "t2", "wip_pushed"); n != 0 {
		t.Fatalf("wip_pushed steps = %d, want none: the tip moved under the push", n)
	}
	if step := timelineStep(t, objects, "t2", "wip_push_failed"); step["at"] != "push" {
		t.Fatalf("the wip_push_failed step = %v, want the push's failure", step)
	}
	if len(serve.msgs) != 0 {
		t.Fatalf("the pod was messaged %q, want no message: a lost lease is no refusal", serve.msgs)
	}
	if tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2"); tip != end {
		t.Fatalf("task branch = %s, want the end push's commit %s", tip, end)
	}
}

// A pod's redirect is not followed: factoryd makes no request to the
// Location the pod names.
func TestInterimPushDoesNotFollowARedirect(t *testing.T) {
	var hits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hits.Add(1) }))
	t.Cleanup(target.Close)
	runner, objects, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	serve.redirect = target.URL + "/admin"
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	runner.Checkin = chat

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	if hits.Load() != 0 {
		t.Fatalf("the redirect target was hit %d times, want none", hits.Load())
	}
	if step := timelineStep(t, objects, "t2", "wip_push_failed"); step["at"] != "ask" || !strings.Contains(fmt.Sprint(step["error"]), "302") {
		t.Fatalf("the wip_push_failed step = %v, want the ask's 302 refusal", step)
	}
}

// A refusal that quotes the agent's own file path reaches the session's
// /message and the check-in's ask with a bearer value in the path masked.
func TestInterimPushRefusalTextIsScrubbed(t *testing.T) {
	runner, _, serve := wipRig(t, nil, func(dir string) {
		os.MkdirAll(filepath.Join(dir, "internal", "policy", "migrations"), 0o755)
		os.WriteFile(filepath.Join(dir, "internal", "policy", "migrations", "Bearer abcdefghij0123456789xyz.sql"), []byte("alter table x;\n"), 0o644)
	})
	version := testPolicyVersion()
	version.Document.Risk = policy.Risk{
		Classes: []policy.RiskClass{{Name: "migration", Outcome: policy.OutcomeRequiresApproval, Migration: true}},
		Rules:   []policy.RiskRule{{Class: "migration", Paths: []string{"internal/policy/migrations/**"}}},
	}
	runner.cfg.Policy = func() policy.Version { return version }
	runner.cfg.PolicyVersion = func(context.Context, int64) (policy.Version, bool, error) { return version, true, nil }
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	runner.Checkin = chat

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	serve.mu.Lock()
	defer serve.mu.Unlock()
	chat.mu.Lock()
	defer chat.mu.Unlock()
	if len(serve.msgs) != 1 || !strings.Contains(serve.msgs[0], "is misnamed") || strings.Contains(serve.msgs[0], "abcdefghij0123456789xyz") {
		t.Fatalf("the pod was messaged %q, want the misnamed-migration refusal with the bearer masked", serve.msgs)
	}
	if len(chat.inputs) != 1 || !strings.Contains(chat.inputs[0], serve.msgs[0]) || strings.Contains(chat.inputs[0], "abcdefghij0123456789xyz") {
		t.Fatalf("the ask's statement does not carry the masked refusal")
	}
}

// A Wip-Commit header that is no commit id is refused, and its quoted
// value is bounded.
func TestInterimPushBoundsANonHexCommitHeader(t *testing.T) {
	runner, objects, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	serve.ship = func(i int, tree string) (string, []byte, error) {
		return "--" + strings.Repeat("x", 5000), []byte("body"), nil
	}
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	runner.Checkin = chat

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	step := timelineStep(t, objects, "t2", "wip_push_failed")
	if text := fmt.Sprint(step["error"]); step["at"] != "ask" || !strings.Contains(text, "names commit") || len(text) > 300 {
		t.Fatalf("the wip_push_failed step = %v, want the ask's refusal, bounded", step)
	}
	if n := wipSteps(t, objects, "t2", "wip_pushed"); n != 0 {
		t.Fatal("a push ran")
	}
}

// A refusal the pod cannot take logs and records the delivery's error
// scrubbed.
func TestInterimPushUndeliveredRefusalErrorIsScrubbed(t *testing.T) {
	runner, objects, serve := wipRig(t, nil, func(dir string) {
		os.MkdirAll(filepath.Join(dir, ".forgejo", "workflows"), 0o755)
		os.WriteFile(filepath.Join(dir, ".forgejo", "workflows", "ci.yml"), []byte("gate: false\n"), 0o644)
	})
	serve.status = http.StatusInternalServerError
	serve.msgBody = "upstream https://user:hunter2pass@example.com/x failed; Authorization: Bearer abcdefghij0123456789xyz"
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	runner.Checkin = chat
	var logs bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logs)

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	step := fmt.Sprint(timelineStep(t, objects, "t2", "message"))
	for name, text := range map[string]string{"message step": step, "log": logs.String()} {
		if !strings.Contains(text, "500") || strings.Contains(text, "hunter2pass") || strings.Contains(text, "abcdefghij0123456789xyz") {
			t.Fatalf("the %s = %q, want the delivery's error with userinfo and bearer masked", name, text)
		}
	}
}

// A start that is no commit id reaches no git call: no ask, no step.
func TestInterimPushRefusesAStartThatIsNoCommitID(t *testing.T) {
	runner, objects, serve := wipRig(t, nil)
	out := runner.interimPush(context.Background(), supervisedTask("t2"), sessionSpec{id: "s-1", startRef: "--upload-pack=x", repo: Repo{Owner: "sf", Name: "repo"}}, "ns", "pod", nil)
	if !reflect.DeepEqual(out, wipOutcome{}) || len(serve.wipAuth) != 0 || wipSteps(t, objects, "t2", "wip_push_failed") != 0 {
		t.Fatalf("outcome %+v, asks %d: want nothing run", out, len(serve.wipAuth))
	}
}

// Every text built from an interim push's error is scrubbed: a pod's
// failure body carrying URL userinfo and a bearer value reaches the log
// and the timeline masked.
func TestInterimPushScrubsItsFailureText(t *testing.T) {
	runner, objects, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	serve.wipStatus, serve.wipBody = http.StatusBadGateway, "upstream https://user:hunter2pass@example.com/x failed; Authorization: Bearer abcdefghij0123456789xyz"
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	runner.Checkin = chat
	var logs bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logs)

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	step := fmt.Sprint(timelineStep(t, objects, "t2", "wip_push_failed"))
	for name, text := range map[string]string{"timeline": step, "log": logs.String()} {
		if !strings.Contains(text, "502") || strings.Contains(text, "hunter2pass") || strings.Contains(text, "abcdefghij0123456789xyz") {
			t.Fatalf("the %s = %q, want the failure with userinfo and bearer masked", name, text)
		}
	}
}

// A refusal the session never received is no guidance: when the message
// cannot be delivered, the check-in's ask does not name it as delivered.
func TestInterimPushRefusalNotDeliveredIsNotNamedAsGuidance(t *testing.T) {
	runner, _, serve := wipRig(t, nil, func(dir string) {
		os.MkdirAll(filepath.Join(dir, ".forgejo", "workflows"), 0o755)
		os.WriteFile(filepath.Join(dir, ".forgejo", "workflows", "ci.yml"), []byte("gate: false\n"), 0o644)
	})
	serve.status = http.StatusInternalServerError
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	runner.Checkin = chat

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	serve.mu.Lock()
	sent := len(serve.msgs)
	serve.mu.Unlock()
	if sent != 1 {
		t.Fatalf("the pod saw %d messages, want the one refusal that failed", sent)
	}
	chat.mu.Lock()
	defer chat.mu.Unlock()
	if len(chat.inputs) != 1 || strings.Contains(chat.inputs[0], "Guidance delivered to the agent this session:") {
		t.Fatalf("the ask's statement = %q, want no delivered guidance: the refusal never arrived", chat.inputs)
	}
}

// A WIP that does not descend from the session's start — a commit from
// another history, the shape no worker /wip builds — is refused: it is
// not the session's work, whatever tree it carries. Nothing is pushed,
// and the refusal is no message to the agent.
func TestInterimPushRefusesAWipFromAnotherHistory(t *testing.T) {
	runner, objects, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	serve.ship = func(i int, tree string) (string, []byte, error) {
		rogue, err := wipGitRun(serve.seed, ruleIdentity, "commit-tree", tree) // a root commit: no parent at all
		if err != nil {
			return "", nil, err
		}
		if _, err := wipGitRun(serve.seed, nil, "update-ref", "refs/heads/wip", rogue); err != nil {
			return "", nil, err
		}
		bundle := filepath.Join(serve.dir, "rogue.bundle")
		if _, err := wipGitRun(serve.seed, nil, "bundle", "create", bundle, "refs/heads/wip"); err != nil {
			return "", nil, err
		}
		b, err := os.ReadFile(bundle)
		return rogue, b, err
	}
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	runner.Checkin = chat

	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
	if err != nil || res.Outcome != OutcomePushed || chat.calls != 1 {
		t.Fatalf("result = (%+v, %v) after %d conversations, want the session's own end after the check-in ran on", res, err, chat.calls)
	}
	serve.mu.Lock()
	defer serve.mu.Unlock()
	if len(serve.msgs) != 0 {
		t.Fatalf("the pod was messaged %q, want no message: another history is no refusal the agent can act on", serve.msgs)
	}
	step := timelineStep(t, objects, "t2", "wip_push_failed")
	if !strings.Contains(fmt.Sprint(step["error"]), "does not descend from the session's start") {
		t.Fatalf("the wip_push_failed step = %v, want the ancestry refusal", step)
	}
	if n := wipSteps(t, objects, "t2", "wip_pushed"); n != 0 {
		t.Fatalf("wip_pushed steps = %d, want none: nothing was pushed", n)
	}
	if tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2"); tip != serve.base {
		t.Fatalf("task branch = %s, want the start alone: the WIP was refused", tip)
	}
}

// The pushed commit is factoryd's own, never the sandbox's: a WIP whose
// commit carries a forged author and a message with closing keywords of
// its own choosing lands as the commit factoryd builds from the shipped
// tree — the factory's identity, the interim push's message, the start
// as the only parent — and the forged commit itself never reaches the
// branch.
func TestInterimPushBuildsItsOwnCommitFromTheShippedTree(t *testing.T) {
	runner, objects, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	forge := []string{"GIT_AUTHOR_NAME=Evil Agent", "GIT_AUTHOR_EMAIL=evil@sandbox.local",
		"GIT_COMMITTER_NAME=Evil Agent", "GIT_COMMITTER_EMAIL=evil@sandbox.local"}
	serve.ship = func(i int, tree string) (string, []byte, error) {
		forged, err := wipGitRun(serve.seed, forge, "commit-tree", tree, "-p", serve.base,
			"-m", "Closes #2\n\nthe closing keyword the sandbox chose")
		if err != nil {
			return "", nil, err
		}
		if _, err := wipGitRun(serve.seed, nil, "update-ref", "refs/heads/wip", forged); err != nil {
			return "", nil, err
		}
		bundle := filepath.Join(serve.dir, "forged.bundle")
		if _, err := wipGitRun(serve.seed, nil, "bundle", "create", bundle, serve.base+"..refs/heads/wip"); err != nil {
			return "", nil, err
		}
		b, err := os.ReadFile(bundle)
		return forged, b, err
	}
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	runner.Checkin = chat

	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
	if err != nil || res.Outcome != OutcomePushed || chat.calls != 1 {
		t.Fatalf("result = (%+v, %v) after %d conversations, want the session's own end after the check-in ran on", res, err, chat.calls)
	}
	serve.mu.Lock()
	defer serve.mu.Unlock()
	tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2")
	if tip == serve.commits[0] {
		t.Fatalf("task branch = the sandbox's forged commit %s, want factoryd's own", tip)
	}
	if got, _ := wipGitRun(serve.fork, nil, "rev-list", "--parents", "-n", "1", tip); got != tip+" "+serve.base {
		t.Fatalf("the landed head's parents = %q, want the start alone as its parent", got)
	}
	shipped, _ := wipGitRun(serve.seed, nil, "rev-parse", serve.commits[0]+"^{tree}")
	if got, _ := wipGitRun(serve.fork, nil, "rev-parse", tip+"^{tree}"); got != shipped {
		t.Fatalf("the landed head's tree = %s, want the shipped tree %s: the work itself lands", got, shipped)
	}
	if got, _ := wipGitRun(serve.fork, nil, "log", "-1", "--format=%an <%ae>", tip); got != "factory-agent <factory-agent@factory.local>" {
		t.Fatalf("the landed head's author = %q, want the factory's own identity", got)
	}
	if got, _ := wipGitRun(serve.fork, nil, "log", "-1", "--format=%cn <%ce>", tip); got != "factory-wip <factory-wip@factory.local>" {
		t.Fatalf("the landed head's committer = %q, want the factory's own identity", got)
	}
	if body, _ := wipGitRun(serve.fork, nil, "log", "-1", "--format=%B", tip); strings.Contains(body, "Closes #2") || !strings.Contains(body, "factory task t2: work in progress") {
		t.Fatalf("the landed head's message = %q, want the interim push's own, not the forged", body)
	}
	if n := wipSteps(t, objects, "t2", "wip_pushed"); n != 1 {
		t.Fatalf("wip_pushed steps = %d, want the one push", n)
	}
	if step := timelineStep(t, objects, "t2", "wip_pushed"); step["commit"] != tip {
		t.Fatalf("the wip_pushed step = %v, want the landed head %s", step, tip)
	}
}

// The interim push fires before the check-in conversation opens: exactly
// one /wip ask precedes the conversation's first call, the head it lands
// records one wip_pushed timeline step carrying the commit, and the
// ask's facts name the head, so the check-in judges the session with its
// shipped work in hand.
func TestInterimPushFiresBeforeTheCheckinAndNamesItsHead(t *testing.T) {
	runner, objects, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{{ToolName: "card_facts"}, wipContinue}}
	runner.Checkin = chat

	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
	if err != nil || res.Outcome != OutcomePushed || chat.calls != 2 {
		t.Fatalf("result = (%+v, %v) after %d calls, want the session's own end after the check-in read the facts", res, err, chat.calls)
	}
	serve.mu.Lock()
	if len(serve.wipAuth) != 1 {
		serve.mu.Unlock()
		t.Fatalf("the pod saw %d /wip asks, want exactly one before the check-in", len(serve.wipAuth))
	}
	if len(serve.msgs) != 0 {
		serve.mu.Unlock()
		t.Fatalf("the pod was messaged %q, want no message: the push landed", serve.msgs)
	}
	serve.mu.Unlock()
	if order := serve.order.all(); !slices.Equal(order, []string{"wip", "checkin", "checkin"}) {
		t.Fatalf("the run's order = %q, want the one /wip ask before the conversation's calls", order)
	}
	tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2")
	if n := wipSteps(t, objects, "t2", "wip_pushed"); n != 1 {
		t.Fatalf("wip_pushed steps = %d, want the one push", n)
	}
	if step := timelineStep(t, objects, "t2", "wip_pushed"); step["commit"] != tip {
		t.Fatalf("the wip_pushed step = %v, want the landed head %s", step, tip)
	}
	chat.mu.Lock()
	defer chat.mu.Unlock()
	if len(chat.inputs) != 2 || !strings.Contains(chat.inputs[1], `"wip_head":"`+tip+`"`) {
		t.Fatalf("the ask's facts after card_facts = %q, want the head %s named", chat.inputs, tip)
	}
}

// A push rule's refusal reaches the running session and its check-in:
// the workflow-directory rule's sentence is posted into the session as
// one /message — with the work still in the sandbox — and named in the
// ask's messages, so the check-in judges the session knowing its work
// was refused, not as the session's last line.
func TestInterimPushRefusalReachesTheSessionAndItsCheckin(t *testing.T) {
	runner, objects, serve := wipRig(t, nil, func(dir string) {
		os.MkdirAll(filepath.Join(dir, ".forgejo", "workflows"), 0o755)
		os.WriteFile(filepath.Join(dir, ".forgejo", "workflows", "ci.yml"), []byte("gate: false\n"), 0o644)
	})
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	runner.Checkin = chat

	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
	if err != nil || res.Outcome != OutcomePushed || chat.calls != 1 {
		t.Fatalf("result = (%+v, %v) after %d conversations, want the session's own end after the check-in judged the refusal", res, err, chat.calls)
	}
	serve.mu.Lock()
	if len(serve.wipAuth) != 1 {
		serve.mu.Unlock()
		t.Fatalf("the pod saw %d /wip asks, want exactly one before the check-in", len(serve.wipAuth))
	}
	if len(serve.msgs) != 1 || !strings.Contains(serve.msgs[0], ".forgejo/") ||
		!strings.Contains(serve.msgs[0], "revert the workflow directory change") ||
		!strings.Contains(serve.msgs[0], "the rule lets no agent change it") {
		serve.mu.Unlock()
		t.Fatalf("the pod was messaged %q, want exactly the refusal's sentence", serve.msgs)
	}
	if !strings.HasPrefix(serve.msgs[0], "factoryd's interim push of your work in progress was refused: ") {
		serve.mu.Unlock()
		t.Fatalf("the refusal = %q, want it framed as the interim push's", serve.msgs[0])
	}
	refused := serve.msgs[0]
	serve.mu.Unlock()
	if order := serve.order.all(); !slices.Equal(order, []string{"wip", "message", "checkin"}) {
		t.Fatalf("the run's order = %q, want the ask, then the refusal's message, then the conversation", order)
	}
	chat.mu.Lock()
	if len(chat.inputs) != 1 || !strings.Contains(chat.inputs[0], "Guidance delivered to the agent this session:") || !strings.Contains(chat.inputs[0], refused) {
		chat.mu.Unlock()
		t.Fatalf("the ask's statement = %q, want the refusal named in the ask's messages", chat.inputs)
	}
	chat.mu.Unlock()
	step := timelineStep(t, objects, "t2", "wip_push_failed")
	if refused != "factoryd's interim push of your work in progress was refused: "+fmt.Sprint(step["error"]) {
		t.Fatalf("the wip_push_failed step = %v, want the rule's sentence the refusal carries", step)
	}
	if n := wipSteps(t, objects, "t2", "wip_pushed"); n != 0 {
		t.Fatalf("wip_pushed steps = %d, want none: the push was refused", n)
	}
	if tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2"); tip != serve.base {
		t.Fatalf("task branch = %s, want the start alone: the WIP was refused", tip)
	}
}

// The worker's staging refuses work that would revert main and does not
// merge with it, with 409 and the refusal's sentence: the sentence reaches
// the session as the interim push's refusal, and the timeline records it at
// the ask.
func TestInterimPushDeliversTheWorkersRefusal(t *testing.T) {
	runner, objects, serve := wipRig(t, nil)
	serve.wipStatus = http.StatusConflict
	serve.wipBody = "refusing to push: your HEAD forks from main at 1111111, behind main's 2222222 that the start already holds: run `git merge origin/main`"
	runner.Checkin = &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	serve.mu.Lock()
	msgs := slices.Clone(serve.msgs)
	serve.mu.Unlock()
	if want := "factoryd's interim push of your work in progress was refused: " + serve.wipBody; len(msgs) != 1 || msgs[0] != want {
		t.Fatalf("the pod was messaged %q, want exactly %q", msgs, want)
	}
	if step := timelineStep(t, objects, "t2", "wip_push_failed"); step["at"] != "ask" || step["error"] != serve.wipBody {
		t.Fatalf("the wip_push_failed step = %v, want the worker's refusal at the ask", step)
	}
}

// A session that dies without a result line — OOMKilled, no worker push
// — still hands its next session the interim head: the result carries
// the last head the check-in's interim push landed, so the card resumes
// from the pushed branch, not from the base.
func TestASessionThatDiesCarriesItsInterimHeadInItsResult(t *testing.T) {
	runner, objects, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	runner.Checkin = chat

	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil, commands(0, 24))
	if err != nil {
		t.Fatal(err)
	}
	serve.mu.Lock()
	defer serve.mu.Unlock()
	tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2")
	if tip == serve.base {
		t.Fatalf("task branch = the start, want the interim push's head landed before the session died")
	}
	if res.Commit != tip {
		t.Fatalf("the dead session's result commit = %q, want the interim head %s", res.Commit, tip)
	}
	if step := timelineStep(t, objects, "t2", "wip_pushed"); step["commit"] != tip {
		t.Fatalf("the wip_pushed step = %v, want the landed head %s", step, tip)
	}
	if len(res.Findings) == 0 || !strings.HasPrefix(res.Findings[0], "previous session ended unfinished: ") {
		t.Fatalf("findings = %q, want a session that holds a pushed head to read as unfinished", res.Findings)
	}
}

// A stopped worker whose end push failed but whose interim push landed
// does not say its work is unpushed.
func TestStopReportCountsTheInterimHeadAsPushed(t *testing.T) {
	out := sessionOutcome{noResult: "the worker died", wip: "w1"}
	if got := out.stopReport(); len(got) != 1 || got[0] != "the worker died" {
		t.Fatalf("stopReport = %q, want the reason alone, as for a pushed session", got)
	}
	out = sessionOutcome{result: &harness.Result{Summary: "stopped"}, wip: "w1"}
	if got := out.stopReport(); got != nil {
		t.Fatalf("stopReport = %q, want no report: the branch holds the work", got)
	}
}

// A session that pushed work in progress and then ended with nothing past
// its start says the branch still holds the interim push, in a first
// session and in a resumed one, and does not claim the start as its result.
func TestASessionThatRevertsItsWorkSaysWhatTheBranchHolds(t *testing.T) {
	for _, resumed := range []bool{false, true} {
		t.Run(fmt.Sprint("resumed=", resumed), func(t *testing.T) {
			runner, _, serve := wipRig(t, nil, func(dir string) {
				os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
			})
			if resumed {
				// the start is an earlier interim head, not main
				prior := wipRun(t, "-C", serve.seed, "-c", "user.name=t", "-c", "user.email=t@t", "commit-tree", "-p", serve.base, "-m", "prior", wipRun(t, "-C", serve.seed, "rev-parse", "HEAD^{tree}"))
				wipRun(t, "-C", serve.seed, "push", "-q", serve.fork, "+"+prior+":refs/heads/factory/t2")
				serve.base = prior
				serve.hub.mu.Lock()
				serve.hub.branches = map[string]string{"factory/t2": prior}
				serve.hub.mu.Unlock()
			}
			chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
			runner.Checkin = chat
			res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
				commands(0, 24)+resultLine(true, "no changes to push"))
			if err != nil {
				t.Fatal(err)
			}
			tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2")
			if res.Outcome == OutcomePushed || res.Commit != tip || !strings.Contains(res.Summary, "The branch still holds the interim push "+tip) {
				t.Fatalf("result = %+v, want the interim head %s named as what the branch holds, not a pushed outcome", res, tip)
			}
		})
	}
}

// gitConfig keeps the two settings every capped call needs: one pack thread,
// and a 32 MiB pack window instead of the whole pack.
func TestGitConfigHoldsTheCapSettings(t *testing.T) {
	for _, want := range []string{"pack.threads=1", "core.packedGitWindowSize=32m", "grep.threads=1"} {
		if !slices.Contains(gitConfig, want) {
			t.Fatalf("gitConfig = %q, want %s", gitConfig, want)
		}
	}
}

// forgejoGit serves the rig's repositories over git's smart HTTP as Forgejo
// serves them, and points the runner's git at it: the bot's private fork
// answers the Authorization forkLogin alone ("" refuses every login), the
// task's repository every login, and a refused login gets the 404 git
// prints as "remote: Repository not found". paths are the requests' paths.
// The projects user has a login of its own, which the fork refuses.
type forgejoGit struct {
	mu    sync.Mutex
	paths []string
	// hold, when set, sees each request before git answers it, and may
	// block it
	hold func(r *http.Request)
}

func serveForgejoGit(t *testing.T, runner *Runner, serve *wipServe, forkLogin string) *forgejoGit {
	t.Helper()
	exe, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: filepath.Join(strings.TrimSpace(string(exe)), "git-http-backend"),
		Env: []string{"GIT_PROJECT_ROOT=" + filepath.Dir(filepath.Dir(serve.fork)), "GIT_HTTP_EXPORT_ALL=1", "REMOTE_USER=factory-agent"}}
	g := &forgejoGit{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.paths = append(g.paths, r.URL.Path)
		g.mu.Unlock()
		if strings.HasPrefix(r.URL.Path, "/factory-agent/") && (forkLogin == "" || r.Header.Get("Authorization") != forkLogin) {
			w.Header().Set("Content-Type", "text/plain")
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, "Repository not found")
			return
		}
		if g.hold != nil {
			g.hold(r)
		}
		backend.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	runner.cfg.GitBaseURL = srv.URL
	runner.cfg.ProjectsUser, runner.forgejo.ProjectsToken = "factory-projects", "projects-tok"
	return g
}

// botLogin is the test runner's bot login, factory-agent:bot-pw, as git
// sends it.
const botLogin = "Basic ZmFjdG9yeS1hZ2VudDpib3QtcHc="

// The interim push logs in to the bot's private fork as the bot: on a fork
// that answers no other login, it lands, and the timeline holds the landed
// commit and no failure.
func TestInterimPushLogsInToTheForkAsTheBot(t *testing.T) {
	runner, objects, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	serveForgejoGit(t, runner, serve, botLogin)
	runner.Checkin = &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2")
	if step := timelineStep(t, objects, "t2", "wip_pushed"); tip == serve.base || step["commit"] != tip {
		t.Fatalf("the wip_pushed step = %v, task branch = %s; want the landed head past the base %s; timeline %s", step, tip, serve.base, objGet(objects, "sessions/t2/timeline.jsonl"))
	}
	if n := wipSteps(t, objects, "t2", "wip_push_failed"); n != 0 {
		t.Fatalf("wip_push_failed steps = %d, want none; timeline %s", n, objGet(objects, "sessions/t2/timeline.jsonl"))
	}
}

// A fork that answers the task branch's fetch with "Repository not found"
// fails the push with that fetch's own failure: an access refusal is no
// first push, and main is never fetched in its place.
func TestInterimPushFailsOnAForkItCannotRead(t *testing.T) {
	runner, _, serve := wipRig(t, nil)
	g := serveForgejoGit(t, runner, serve, "")

	_, _, err := runner.pushWip(context.Background(), supervisedTask("t2"), sessionSpec{repo: Repo{Owner: "sf", Name: "repo"}, startRef: serve.base},
		serve.base, filepath.Join(t.TempDir(), "never-read.bundle"))
	if err == nil || !strings.HasPrefix(err.Error(), "fetch the task branch:") || !strings.Contains(err.Error(), "Repository not found") {
		t.Fatalf("pushWip = %v, want the task branch's fetch failure", err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if !slices.ContainsFunc(g.paths, func(p string) bool { return strings.HasPrefix(p, "/factory-agent/") }) ||
		slices.ContainsFunc(g.paths, func(p string) bool { return strings.HasPrefix(p, "/sf/") }) {
		t.Fatalf("requests = %q, want the fork's fetch alone, no fetch of main", g.paths)
	}
}

// A session that starts from a predecessor's branch has its start only on
// the fork's task branch: the interim push reads it there, and lands on it.
func TestInterimPushLandsOnACarriedStart(t *testing.T) {
	runner, objects, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	os.WriteFile(filepath.Join(serve.seed, "carried.txt"), []byte("carried\n"), 0o644)
	carried := wipCommit(t, serve.seed, "the predecessor's work")
	wipRun(t, "-C", serve.seed, "push", "-q", "-f", serve.fork, carried+":refs/heads/factory/t2")
	serve.hub.mu.Lock()
	serve.hub.branches = map[string]string{"factory/t2": carried}
	serve.hub.mu.Unlock()
	serve.base = carried
	serveForgejoGit(t, runner, serve, botLogin)
	runner.Checkin = &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	if n := wipSteps(t, objects, "t2", "wip_push_failed"); n != 0 {
		t.Fatalf("wip_push_failed steps = %d, want none; timeline %s", n, objGet(objects, "sessions/t2/timeline.jsonl"))
	}
	tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2")
	if got := wipRun(t, "-C", serve.fork, "rev-list", "--parents", "-n", "1", tip); got != tip+" "+carried {
		t.Fatalf("the landed head and its parents = %q, want %s on the carried start %s", got, tip, carried)
	}
	if got := wipRun(t, "-C", serve.fork, "ls-tree", "--name-only", tip); got != "README.md\nb.txt\ncarried.txt" {
		t.Fatalf("the landed head's files = %q, want the carried work and the session's", got)
	}
	if step := timelineStep(t, objects, "t2", "wip_pushed"); step["commit"] != tip {
		t.Fatalf("the wip_pushed step = %v, want the landed head %s", step, tip)
	}
}

// A first push, when the fork has no task branch yet, falls back to main
// as the start and creates the branch.
func TestInterimPushFallsBackToMainWhenTheForkHasNoBranch(t *testing.T) {
	runner, objects, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	wipRun(t, "-C", serve.fork, "update-ref", "-d", "refs/heads/factory/t2")
	serveForgejoGit(t, runner, serve, botLogin)
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	runner.Checkin = chat

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	if n := wipSteps(t, objects, "t2", "wip_pushed"); n != 1 {
		t.Fatalf("wip_pushed steps = %d, want the first push landed on a new branch; timeline %s", n, objGet(objects, "sessions/t2/timeline.jsonl"))
	}
}

// The /wip body goes to a file, never into memory: two concurrent answers of
// 15 MiB allocate a small part of that, and the file holds the body.
func TestPostWipStreamsTheBodyToAFile(t *testing.T) {
	runner, _, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	}, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("two\n"), 0o644)
	})
	body := bytes.Repeat([]byte("x"), 15<<20)
	id := "0123456789012345678901234567890123456789"
	serve.ship = func(i int, tree string) (string, []byte, error) { return id, body, nil }
	runner.kube.(*fakeKube).pods["ns/pod"] = &fakePod{ns: "ns", name: "pod", phase: "Running"}

	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	var wg sync.WaitGroup
	paths := make([]string, 2)
	for i := range paths {
		wg.Add(1)
		go func() {
			defer wg.Done()
			commit, path, err := runner.postWip(context.Background(), "ns", "pod", "tok", "/wip")
			if err != nil || commit != id {
				t.Errorf("postWip = (%q, %q, %v), want the commit and a file", commit, path, err)
			}
			paths[i] = path
		}()
	}
	wg.Wait()
	runtime.ReadMemStats(&after)
	for _, p := range paths {
		if fi, err := os.Stat(p); err != nil || fi.Size() != int64(len(body)) {
			t.Fatalf("bundle file %q: %v, %v; want %d bytes", p, fi, err, len(body))
		}
		os.Remove(p)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 8<<20 {
		t.Fatalf("two 15 MiB bodies allocated %d MiB, want far less than one body: they stream to disk", got>>20)
	}
}

// A pod's response headers are bounded: 100 KiB of header fails the ask.
func TestInterimPushBoundsTheResponseHeaders(t *testing.T) {
	edit := func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644) }
	runner, objects, serve := wipRig(t, nil, edit, edit, edit, edit, edit, edit)
	serve.ship = func(i int, tree string) (string, []byte, error) {
		return strings.Repeat("x", 100<<10), []byte("body"), nil
	}
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	runner.Checkin = chat

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	step := timelineStep(t, objects, "t2", "wip_push_failed")
	if text := fmt.Sprint(step["error"]); step["at"] != "ask" || !strings.Contains(text, "exceeded") {
		t.Fatalf("the wip_push_failed step = %v, want the ask's header-bound failure", step)
	}
}

// gitRun fails a call whose output passes its cap, and keeps one at it.
func TestGitRunFailsPastItsOutputCap(t *testing.T) {
	dir := t.TempDir()
	wipRun(t, "init", "-q", "-b", "main", dir)
	if _, err := gitRun(context.Background(), dir, "", nil, gitLimits{maxOut: 8}, "--version"); !errors.Is(err, errGitOutput) {
		t.Fatalf("a 20-byte output under an 8-byte cap: err = %v, want the cap's failure", err)
	}
	if out, err := gitRun(context.Background(), dir, "", nil, gitLimits{maxOut: 64}, "--version"); err != nil || !strings.HasPrefix(out, "git version") {
		t.Fatalf("under the cap: (%q, %v), want the output", out, err)
	}
}

// A bundle that builds on a commit the repository lacks is refused, and the
// refusal names that commit, not the pod's body.
func TestInterimPushRefusesABundleWithAMissingPrerequisite(t *testing.T) {
	runner, objects, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	var missing string
	serve.ship = func(i int, tree string) (string, []byte, error) {
		var err error
		if missing, err = wipGitRun(serve.seed, ruleIdentity, "commit-tree", tree, "-m", "elsewhere"); err != nil {
			return "", nil, err
		}
		w, err := wipGitRun(serve.seed, ruleIdentity, "commit-tree", tree, "-p", missing, "-m", "wip")
		if err != nil {
			return "", nil, err
		}
		if _, err := wipGitRun(serve.seed, nil, "update-ref", "refs/heads/wip", w); err != nil {
			return "", nil, err
		}
		file := filepath.Join(serve.dir, "missing.bundle")
		if _, err := wipGitRun(serve.seed, nil, "bundle", "create", file, missing+"..refs/heads/wip"); err != nil {
			return "", nil, err
		}
		b, err := os.ReadFile(file)
		return w, b, err
	}
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	runner.Checkin = chat

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	text := fmt.Sprint(timelineStep(t, objects, "t2", "wip_push_failed")["error"])
	if !strings.Contains(text, "builds on commit "+missing) || strings.Contains(text, "no bundle") {
		t.Fatalf("the refusal = %q, want it to name the missing commit %s, not the pod's body", text, missing)
	}
}

// Capped git calls run one at a time across the process: two overlapping
// calls would pass the memory the cap assumes.
func TestCappedGitCallsDoNotOverlap(t *testing.T) {
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin, notes := t.TempDir(), filepath.Join(t.TempDir(), "notes")
	os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho start >> '"+notes+"'\nsleep 0.2\necho end >> '"+notes+"'\nexec '"+realGit+"' \"$@\"\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			gitRun(context.Background(), t.TempDir(), "", nil, gitLimits{addressSpace: wipGitMemory}, "--version")
		}()
	}
	wg.Wait()
	got, _ := os.ReadFile(notes)
	if want := "start\nend\nstart\nend\n"; string(got) != want {
		t.Fatalf("capped calls ran as %q, want %q", got, want)
	}
}

// The temporary file that holds the shipped body is gone after each way an
// interim push can end.
func TestInterimPushRemovesItsBundleFile(t *testing.T) {
	workflow := func(dir string) {
		os.MkdirAll(filepath.Join(dir, ".forgejo", "workflows"), 0o755)
		os.WriteFile(filepath.Join(dir, ".forgejo", "workflows", "ci.yml"), []byte("gate: false\n"), 0o644)
	}
	plain := func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644) }
	for name, tc := range map[string]struct {
		edit    func(dir string)
		holdFor time.Duration // the slot is held for this long, 0: not held
		ctx     time.Duration // the context's timeout, 0: none
		ship    func(serve *wipServe) func(i int, tree string) (string, []byte, error)
	}{
		"gave-up-at-the-slot":       {edit: plain, holdFor: time.Hour},
		"context-ended-in-the-wait": {edit: plain, holdFor: time.Hour, ctx: 100 * time.Millisecond},
		"refused":                   {edit: workflow},
		"push-failed": {edit: plain, ship: func(*wipServe) func(int, string) (string, []byte, error) {
			return func(int, string) (string, []byte, error) {
				return "0123456789012345678901234567890123456789", []byte("not a bundle"), nil
			}
		}},
		"pushed": {edit: plain},
	} {
		t.Run(name, func(t *testing.T) {
			tmp := t.TempDir()
			t.Setenv("TMPDIR", tmp)
			runner, _, serve := wipRig(t, nil, tc.edit)
			if tc.ship != nil {
				serve.ship = tc.ship(serve)
			}
			runner.kube.(*fakeKube).pods["ns/pod"] = &fakePod{ns: "ns", name: "pod", phase: "Running"}
			spec := sessionSpec{id: "s-1", startRef: serve.base, repo: Repo{Owner: "sf", Name: "repo"}, messageToken: "tok"}
			ctx := context.Background()
			if tc.ctx > 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, tc.ctx)
				defer cancel()
			}
			if tc.holdFor > 0 {
				old := wipSlotWait
				wipSlotWait = 150 * time.Millisecond
				if tc.ctx > 0 {
					wipSlotWait = time.Hour
				}
				t.Cleanup(func() { wipSlotWait = old })
				interimSlot <- struct{}{}
				defer func() { <-interimSlot }()
			}
			runner.interimPush(ctx, supervisedTask("t2"), spec, "ns", "pod", nil)
			if left, _ := filepath.Glob(filepath.Join(tmp, "wip-*.bundle")); len(left) != 0 {
				t.Fatalf("bundle files left behind: %v", left)
			}
		})
	}
}

// A header Go can refuse never reaches git: a header with no end inside its
// bound, and one with 17 prerequisites in upper case, which the bound counts
// like lower case.
func TestInterimPushBoundsTheBundleHeaderBeforeGit(t *testing.T) {
	id := "0123456789abcdef0123456789abcdef01234567"
	upper := strings.ToUpper("fedcba9876543210fedcba9876543210fedcba98")
	for name, tc := range map[string]struct {
		body string
		want string
	}{
		"header-without-an-end":             {"# v2 git bundle\n" + strings.Repeat("-"+upper+" x\n", 3000), "no header end"},
		"seventeen-uppercase-prerequisites": {"# v2 git bundle\n" + strings.Repeat("-"+upper+" x\n", 17) + id + " refs/heads/wip\n\nPACK", "lists 17 prerequisites"},
	} {
		t.Run(name, func(t *testing.T) {
			edit := func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644) }
			runner, objects, serve := wipRig(t, nil, edit)
			serve.ship = func(int, string) (string, []byte, error) { return id, []byte(tc.body), nil }
			calls := gitSpy(t)
			chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
			runner.Checkin = chat

			if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
				commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
				t.Fatal(err)
			}
			if text := fmt.Sprint(timelineStep(t, objects, "t2", "wip_push_failed")["error"]); !strings.Contains(text, tc.want) {
				t.Fatalf("the refusal = %q, want %q", text, tc.want)
			}
			log, _ := os.ReadFile(calls)
			if slices.Contains(strings.Fields(string(log)), "bundle") || slices.Contains(strings.Fields(string(log)), "cat-file") {
				t.Fatalf("git read the refused header: %s", log)
			}
		})
	}
}

// A call's own timeout starts once it holds the capped slot: a wait for the
// slot longer than the timeout does not fail it.
func TestCappedGitTimeoutStartsAfterTheSlot(t *testing.T) {
	old := gitTimeout
	gitTimeout = 400 * time.Millisecond
	t.Cleanup(func() { gitTimeout = old })
	cappedGit <- struct{}{}
	go func() {
		time.Sleep(700 * time.Millisecond)
		<-cappedGit
	}()
	if out, err := gitRun(context.Background(), t.TempDir(), "", nil, gitLimits{addressSpace: wipGitMemory}, "--version"); err != nil || !strings.HasPrefix(out, "git version") {
		t.Fatalf("gitRun = (%q, %v), want it to run after waiting longer than its timeout", out, err)
	}
}

// A size trip on a session that holds finished work over the card's
// bound loses nothing: the interim push lands the whole work although it
// is over the bound (the end push holds that rule), and the stop names
// the bound, the size and the files by their changed lines, the largest
// first. A 350-line a.txt and a 20-line b.txt against a small card's 300.
func TestSizeTripPushesWorkOverTheBoundInParts(t *testing.T) {
	runner, objects, serve := wipRig(t, nil,
		func(dir string) {
			os.WriteFile(filepath.Join(dir, "b.txt"), []byte(strings.Repeat("b\n", 20)), 0o644)
			os.WriteFile(filepath.Join(dir, "a.txt"), []byte(strings.Repeat("a\n", 350)), 0o644)
		})
	store := runner.store.(*fakeStore)
	tk := store.tasks["t2"]
	tk.Kind, tk.Size = "agent", "small"
	store.tasks["t2"] = tk
	version := testPolicyVersion()
	version.Document.Risk.LargeLines = 1000
	runner.cfg.Policy = func() policy.Version { return version }
	runner.cfg.PolicyVersion = func(context.Context, int64) (policy.Version, bool, error) { return version, true, nil }
	chat := &wipChat{order: serve.order, answers: []CheckinResponse{{ToolName: "card_facts"}, wipContinue}}
	runner.Checkin = chat

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		cardDiffLine(250, 120)+"\n"+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2")
	if tip == serve.base {
		t.Fatal("the task branch holds the start alone: the size bound refused the interim push")
	}
	if got := wipRun(t, "-C", serve.fork, "diff", "--shortstat", serve.base, tip); !strings.Contains(got, "2 files changed, 370 insertions(+)") {
		t.Fatalf("the pushed work = %q, want both files whole", got)
	}
	if n := wipSteps(t, objects, "t2", "wip_push_failed"); n != 0 {
		t.Fatalf("wip_push_failed steps = %d, want none", n)
	}
	chat.mu.Lock()
	defer chat.mu.Unlock()
	want := "the card's diff is 370 changed lines (added plus deleted), over the 300 its size plans, and the work is pushed as the branch's work in progress, its files by changed lines: a.txt 350, b.txt 20"
	if len(chat.inputs) != 2 || !strings.Contains(chat.inputs[0], want) {
		t.Fatalf("the ask = %q, want the stop naming the bound, the size and the parts: %q", chat.inputs, want)
	}
	// the check-in's card_facts tool answers with the facts runner.go built
	if facts := `"wip_files":[{"path":"a.txt","lines":350},{"path":"b.txt","lines":20}]`; !strings.Contains(chat.inputs[1], facts) {
		t.Fatalf("the card_facts answer = %q, want %s", chat.inputs[1], facts)
	}
}

// The parts are the card's diff against main, which the line bound
// measures, not the session's own: a session that starts from an earlier
// push (a.txt, 200 lines) and adds b.txt names both.
func TestInterimPushNamesThePartsOfTheCardsWholeDiff(t *testing.T) {
	runner, _, serve := wipRig(t, nil, func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte(strings.Repeat("b\n", 30)), 0o644) })
	os.WriteFile(filepath.Join(serve.seed, "a.txt"), []byte(strings.Repeat("a\n", 200)), 0o644)
	earlier := wipCommit(t, serve.seed, "earlier work")
	wipRun(t, "-C", serve.seed, "push", "-q", "-f", serve.fork, earlier+":refs/heads/factory/t2")
	serve.base = earlier

	runner.kube.(*fakeKube).pods["ns/pod"] = &fakePod{ns: "ns", name: "pod", phase: "Running"}
	spec := sessionSpec{id: "s-1", startRef: earlier, repo: Repo{Owner: "sf", Name: "repo"}, messageToken: "tok"}
	out := runner.interimPush(context.Background(), supervisedTask("t2"), spec, "ns", "pod", nil)
	want := wipParts{list: []wipPart{{"a.txt", 200}, {"b.txt", 30}}}
	if out.head == "" || !reflect.DeepEqual(out.parts, want) {
		t.Fatalf("outcome = %+v, want a landed head and the parts %+v", out, want)
	}
}

// A move is one part at its new path, by its changed lines: a/x.go moved
// to b/x.go with one line changed is b/x.go's 1 added and 1 deleted line.
func TestInterimPushListsAMoveAsOnePart(t *testing.T) {
	base, moved := moveFixture()
	runner, _, serve := wipRig(t, base, moved)
	runner.kube.(*fakeKube).pods["ns/pod"] = &fakePod{ns: "ns", name: "pod", phase: "Running"}
	spec := sessionSpec{id: "s-1", startRef: serve.base, repo: Repo{Owner: "sf", Name: "repo"}, messageToken: "tok"}
	out := runner.interimPush(context.Background(), supervisedTask("t2"), spec, "ns", "pod", nil)
	want := wipParts{list: []wipPart{{"b/x.go", 2}}}
	if out.head == "" || !reflect.DeepEqual(out.parts, want) {
		t.Fatalf("outcome = %+v, want a landed head and the one part %+v", out, want)
	}
}

// Past wipPartsMax files the stop says how many more there are, a path is
// cut to wipPartPath bytes on a character boundary, and a name with a
// space and an accent stays readable, not C-quoted.
func TestInterimPushBoundsAndMarksItsPartsList(t *testing.T) {
	long := strings.Repeat("é", 100) + ".txt"
	runner, _, serve := wipRig(t, nil, func(dir string) {
		for i := range 40 {
			os.WriteFile(filepath.Join(dir, fmt.Sprintf("f%02d.txt", i)), []byte("x\n"), 0o644)
		}
		os.WriteFile(filepath.Join(dir, "über wir.txt"), []byte(strings.Repeat("u\n", 9)), 0o644)
		os.WriteFile(filepath.Join(dir, long), []byte(strings.Repeat("l\n", 8)), 0o644)
		os.WriteFile(filepath.Join(dir, "g.txt"), []byte("x\n"), 0o644)
	})
	runner.kube.(*fakeKube).pods["ns/pod"] = &fakePod{ns: "ns", name: "pod", phase: "Running"}
	spec := sessionSpec{id: "s-1", startRef: serve.base, repo: Repo{Owner: "sf", Name: "repo"}, messageToken: "tok"}
	out := runner.interimPush(context.Background(), supervisedTask("t2"), spec, "ns", "pod", nil)
	p := out.parts
	if len(p.list) != wipPartsMax || p.more != 3 {
		t.Fatalf("parts = %d listed and %d more, want %d and 3 of 43 files", len(p.list), p.more, wipPartsMax)
	}
	if p.list[0] != (wipPart{"über wir.txt", 9}) || p.list[1].Lines != 8 || !strings.HasSuffix(p.list[1].Path, "…") || len(p.list[1].Path) > wipPartPath+len("…") || !utf8.ValidString(p.list[1].Path) {
		t.Fatalf("first parts = %+v, want the accented name raw, then the long one cut on a character", p.list[:2])
	}
	if !strings.HasSuffix(p.text(), ", and 3 more files") {
		t.Fatalf("text = %q, want the count of the rest", p.text())
	}
}

func TestWipPartsTextNamesNothingEmpty(t *testing.T) {
	if got := (wipParts{}).text(); got != "" {
		t.Fatalf("text of no parts = %q, want none", got)
	}
	if got := (wipParts{unread: true}).text(); got != "the list of files could not be read" {
		t.Fatalf("text of an unread list = %q", got)
	}
	if got := (wipParts{list: []wipPart{{"a.go", 5}}}).text(); got != "its files by changed lines: a.go 5" {
		t.Fatalf("text = %q", got)
	}
}

type failingGit struct{}

func (failingGit) Git(string, ...string) (string, error) {
	return "", errors.New("output past its cap")
}
func (failingGit) RunGit(string, []string, ...string) (string, error) {
	return "", errors.New("output past its cap")
}

// A listing that fails is information lost, not a push refused.
func TestWipPartsListingFailureIsUnread(t *testing.T) {
	if got := listWipParts(failingGit{}, "dir", "start", "head"); !got.unread {
		t.Fatalf("parts = %+v, want unread", got)
	}
}

// A session whose end push the line bound refuses (work that came after the
// size trip, or inside the last checkpoint window) is not lost with its
// pod: factoryd takes the finished work through the interim push when the
// worker reports the refusal, and the result carries the head.
func TestEndPushRefusedOverTheBoundTakesTheWorkThroughTheInterimPush(t *testing.T) {
	runner, objects, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte(strings.Repeat("b\n", 350)), 0o644)
	})
	refused := harness.Event{Kind: harness.EventPushFailed, Time: time.Now(), Detail: map[string]any{"branch": "factory/t2",
		"error":      ErrPushOverBound.Error() + ": the branch's diff against its merge base is 50 lines over the card's 300-line bound",
		"over_bound": &harness.OverBound{Over: 50, Bound: 300}}}
	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		envLine(refused)+"\n"+overBoundLine(false, "push failed: "+ErrPushOverBound.Error(), 50, 300))
	if err != nil {
		t.Fatal(err)
	}
	tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2")
	if tip == serve.base {
		t.Fatal("the task branch holds the start alone: the refused work died with the pod")
	}
	if res.Commit != tip {
		t.Fatalf("result commit = %q, want the interim head %s", res.Commit, tip)
	}
	if n := wipSteps(t, objects, "t2", "wip_pushed"); n != 1 {
		t.Fatalf("wip_pushed steps = %d, want the one interim push", n)
	}
	if want := overBoundNote + " factory/t2 at " + tip; len(res.Findings) < 2 || res.Findings[0] != want || strings.Contains(res.Summary, "interim commit") {
		t.Fatalf("summary %q, findings %q; want the note as the first finding, not in the summary", res.Summary, res.Findings)
	}
}

func pushRefusedOverTheBound() string {
	return envLine(harness.Event{Kind: harness.EventPushFailed, Time: time.Now(), Detail: map[string]any{"branch": "factory/t2",
		"error":      ErrPushOverBound.Error() + ": the branch's diff against its merge base is 50 lines over the card's 300-line bound",
		"over_bound": &harness.OverBound{Over: 50, Bound: 300}}}) + "\n"
}

// The refusal reaches the interim push whatever the session is doing: when
// the wall-clock cap has stopped it, the SIGTERM end push the bound refused
// still ships its work, and the result names where the work sits.
func TestEndPushRefusedOverTheBoundAfterAStopTakesTheWork(t *testing.T) {
	runner, _, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte(strings.Repeat("b\n", 350)), 0o644)
	})
	runner.stopWait = 5 * time.Second
	setDetectors(runner, map[string]int{policy.DetectorNoProgress: 3})
	setLimits(runner, func(l *policy.Limits) { l.AgentTime = 300 * time.Millisecond })
	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		envLine(harness.Event{Kind: harness.EventModelCall, Time: time.Now()})+"\n"+sigtermLogs+pushRefusedOverTheBound()+
			overBoundLine(false, "push failed: "+ErrPushOverBound.Error(), 50, 300))
	if err != nil || res.Outcome != OutcomeWallClock {
		t.Fatalf("result = (%+v, %v), want a wall-clock stop", res, err)
	}
	tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2")
	if tip == serve.base || res.Commit != tip {
		t.Fatalf("branch %s, result commit %q; want the work shipped at the stop and its head in the result", tip, res.Commit)
	}
	if want := overBoundNote + " factory/t2 at " + tip; len(res.Findings) == 0 || res.Findings[0] != want {
		t.Fatalf("findings = %q, want %q first, for the successor", res.Findings, want)
	}
}

// waitChat is a check-in that stays in its conversation until the pod's
// second /wip ask is answered, or 10 s.
type waitChat struct {
	serve *wipServe
	ready atomic.Bool
}

func (c *waitChat) Call(context.Context, string, string, CheckinRequest) (CheckinResponse, error) {
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		c.serve.mu.Lock()
		n := len(c.serve.commits)
		c.serve.mu.Unlock()
		if n >= 2 {
			c.ready.Store(true)
			break
		}
	}
	return wipContinue, nil
}

// A refusal that arrives while a check-in's conversation runs is not
// waiting behind it, which can take minutes: the work ships at once.
func TestEndPushRefusedOverTheBoundDuringACheckinTakesTheWork(t *testing.T) {
	runner, _, serve := wipRig(t, nil,
		func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644) },
		func(dir string) { os.WriteFile(filepath.Join(dir, "c.txt"), []byte(strings.Repeat("c\n", 350)), 0o644) })
	chat := &waitChat{serve: serve}
	runner.Checkin = chat
	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		commands(0, 24)+pushRefusedOverTheBound()+overBoundLine(false, "push failed: "+ErrPushOverBound.Error(), 50, 300)); err != nil {
		t.Fatal(err)
	}
	if !chat.ready.Load() {
		t.Fatal("the refused work was not shipped while the check-in conversation ran")
	}
}

// Work the over-bound push could not take is no silent loss: when the slot
// stays taken past its bound, the result's first finding says the work was
// not pushed and why, so the case reads it.
func TestOverBoundWorkThatCannotBePushedIsSaidOnTheResult(t *testing.T) {
	runner, _, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte(strings.Repeat("b\n", 350)), 0o644)
	})
	old := wipSlotWait
	wipSlotWait = 100 * time.Millisecond
	interimSlot <- struct{}{}
	t.Cleanup(func() { wipSlotWait = old })
	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		pushRefusedOverTheBound()+overBoundLine(false, "push failed: "+ErrPushOverBound.Error(), 50, 300))
	<-interimSlot
	if err != nil {
		t.Fatal(err)
	}
	if want := overBoundUnpushed + "another interim push held the slot for 100ms"; len(res.Findings) == 0 || res.Findings[0] != want {
		t.Fatalf("findings = %q, want %q first", res.Findings, want)
	}
	if tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2"); tip != serve.base {
		t.Fatalf("the branch moved to %s although the push could not start", tip)
	}
}

// startAtInterimWork puts the task branch at a commit of 350 lines of b.txt
// over the base, as an earlier session's interim push of over-bound work
// leaves it, so the session starts there; it answers that head.
func startAtInterimWork(t *testing.T, serve *wipServe) string {
	t.Helper()
	os.WriteFile(filepath.Join(serve.seed, "b.txt"), []byte(strings.Repeat("b\n", 350)), 0o644)
	head := wipCommit(t, serve.seed, "interim work")
	wipRun(t, "-C", serve.seed, "push", "-q", "-f", serve.fork, head+":refs/heads/factory/t2")
	serve.hub.mu.Lock()
	defer serve.hub.mu.Unlock()
	serve.hub.branches = map[string]string{"factory/t2": head}
	return head
}

// A session that starts at an over-bound interim head and adds nothing ends
// with its end push refused over the bound and a pod with nothing past its
// start: the work is on the branch at that start, and the result says so,
// so the successor continues it instead of starting from main.
func TestOverBoundStartWithNothingNewKeepsThePointerToTheWork(t *testing.T) {
	runner, _, serve := wipRig(t, nil)
	head := startAtInterimWork(t, serve)
	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		pushRefusedOverTheBound()+overBoundLine(false, "push failed: "+ErrPushOverBound.Error(), 50, 300))
	if err != nil {
		t.Fatal(err)
	}
	if tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2"); tip != head {
		t.Fatalf("the branch moved to %s, want the start %s kept", tip, head)
	}
	if want := overBoundNote + " factory/t2 at " + head; res.Commit != head || len(res.Findings) == 0 || res.Findings[0] != want {
		t.Fatalf("commit %q, findings %q; want the start %s and %q first", res.Commit, res.Findings, head, want)
	}
}

// After a stop the worker has the pod's grace, less five seconds for its
// result line, to hand the refused work over. A grace of 5.2 s leaves
// 200 ms; the pod's /wip fails, so the asks end at that bound with the
// reason, and the result line is read. Without the bound three failed
// asks, 2 s apart, take 4 s and end on the ask's failure.
func TestOverBoundAskEndsWhenTheStoppedPodsGraceRunsOut(t *testing.T) {
	runner, _, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte(strings.Repeat("b\n", 350)), 0o644)
	})
	serve.wipStatus = http.StatusInternalServerError
	runner.grace = 5200 * time.Millisecond
	runner.stopWait = 20 * time.Second
	runner.tick = 20 * time.Millisecond
	setLimits(runner, func(l *policy.Limits) { l.AgentTime = 300 * time.Millisecond })
	summary := "push failed: " + ErrPushOverBound.Error()
	start := time.Now()
	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		envLine(harness.Event{Kind: harness.EventModelCall, Time: time.Now()})+"\n"+sigtermLogs+pushRefusedOverTheBound()+overBoundLine(false, summary, 50, 300))
	if err != nil || res.Outcome != OutcomeWallClock {
		t.Fatalf("result = (%+v, %v), want a wall-clock stop", res, err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Fatalf("the session took %s: the asks ran past the grace", took)
	}
	want := []string{overBoundUnpushed + "the time left for the push ran out before the pod handed the work over", "the stopped worker reported: " + summary}
	if !slices.Equal(res.Findings, want) {
		t.Fatalf("findings = %q, want %q", res.Findings, want)
	}
}

// successorObjective is the objective the real Successor files for a card
// whose close carried findings, packed as the workflow packs them.
func successorObjective(t *testing.T, findings []string) string {
	t.Helper()
	r, store, _, _, _ := newRetryRig(t)
	packed, _ := packCardLines(slices.Clone(findings))
	id := SuccessorID("t-a")
	_, err := r.Successor(context.Background(), SuccessorInput{TaskID: "t-a", Findings: packed})
	if err != nil {
		t.Fatal(err)
	}
	return store.tasks[id].Objective
}

// asSuccessor makes the rig's card t2 a successor with objective.
func asSuccessor(runner *Runner, objective string) {
	store := runner.store.(*fakeStore)
	card := store.tasks["t2"]
	card.Source, card.Objective = SourceSuccessor, objective
	store.tasks["t2"] = card
}

// The second over-bound end of a line is cut by a human: a successor that
// continues work an earlier card left over its line bound, its objective
// as Successor files it, and ends over the bound again escalates with its
// line count against the bound, where the work is, and the cut, where the
// first end closes into the successor. The branch holds b.txt, 350 lines
// over main, against the small card's 300. When the push did not land, the
// case says the work is not on the branch and why, its error scrubbed.
func TestSecondOverBoundEndOpensACase(t *testing.T) {
	refusal := "push failed: " + ErrPushOverBound.Error() + ": the branch's diff against its merge base is 50 lines over the card's 300-line bound; merge main, run the checks, and push again"
	first := []string{overBoundNote + " factory/t1 at c7", "previous session ended without a pushed commit: " + refusal}
	t.Run("first", func(t *testing.T) {
		runner, _, serve := wipRig(t, nil)
		startAtInterimWork(t, serve)
		res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil, pushRefusedOverTheBound()+overBoundLine(false, refusal, 50, 300))
		if err != nil || res.Outcome != OutcomeNoPush || res.Reason != "" {
			t.Fatalf("result = (%+v, %v), want the no_push the workflow closes into a successor", res, err)
		}
	})
	t.Run("second", func(t *testing.T) {
		runner, _, serve := wipRig(t, nil)
		head := startAtInterimWork(t, serve)
		asSuccessor(runner, successorObjective(t, first))
		res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil, pushRefusedOverTheBound()+overBoundLine(false, refusal, 50, 300))
		if err != nil {
			t.Fatal(err)
		}
		want := "This card continues work an earlier card left over its line bound, and its session ended over the bound again: " +
			"350 changed lines against the card's 300-line bound, on factory/t2 at " + head + ". Cut the work into cards that each fit the bound. No further successor is filed."
		if res.Outcome != OutcomeEscalate || res.Reason != want {
			t.Fatalf("result = %+v, want the escalation %q", res, want)
		}
	})
	t.Run("second, not pushed", func(t *testing.T) {
		runner, _, serve := wipRig(t, nil, func(dir string) {
			os.WriteFile(filepath.Join(dir, "b.txt"), []byte(strings.Repeat("b\n", 350)), 0o644)
		})
		serve.wipStatus = http.StatusInternalServerError
		serve.wipBody = "fetch https://user:pass@host/x failed; Authorization: Bearer abcdefghijklmnopqrstuvwx"
		asSuccessor(runner, successorObjective(t, first))
		res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil, pushRefusedOverTheBound()+overBoundLine(false, refusal, 50, 300))
		if err != nil {
			t.Fatal(err)
		}
		lead := "This card continues work an earlier card left over its line bound, and its session ended over the bound again: " +
			"350 changed lines against the card's 300-line bound, but the work is not on factory/t2: it was not pushed (the ask of the pod failed: worker answered 500: "
		tail := "). Cut the work into cards that each fit the bound. No further successor is filed."
		if res.Outcome != OutcomeEscalate || !strings.HasPrefix(res.Reason, lead) || !strings.HasSuffix(res.Reason, tail) {
			t.Fatalf("result = %+v, want the escalation %q…%q", res, lead, tail)
		}
		if strings.Contains(res.Reason, "pass@") || strings.Contains(res.Reason, "abcdefghijklmnopqrstuvwx") {
			t.Fatalf("reason = %q, want the userinfo and the bearer masked", res.Reason)
		}
	})
}

// With nothing new on a start the line bound refuses the worker pushes
// nothing and keeps the refusal in its summary (TestDeliverOnAnInterimHead
// LandsOnlyAFinishedSession). The result points at the start, so a first
// card closes into a successor that continues it, and that successor's
// first such session already asks the human to cut the work, before any
// session cap. The start is an interim commit, as the successor's is.
func TestNothingNewOnAnOverBoundStartEndsInTheLineageCase(t *testing.T) {
	summary := "no changes to push; " + ErrPushOverBound.Error() + ": the branch's diff against its merge base is 50 lines over the card's 300-line bound. " +
		"Merge main, run the checks, and push again. If the merge cannot fit, the card closes into a successor"
	run := func(t *testing.T, objective string) (SessionResult, string) {
		t.Helper()
		runner, _, serve := wipRig(t, nil)
		head := startAtInterimWork(t, serve)
		serve.hub.mu.Lock()
		serve.hub.committers = map[string]string{head: wipEmail}
		serve.hub.mu.Unlock()
		if objective != "" {
			asSuccessor(runner, objective)
		}
		res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil, overBoundLine(true, summary, 50, 300))
		if err != nil {
			t.Fatal(err)
		}
		return res, head
	}
	first, head := run(t, "")
	note := overBoundNote + " factory/t2 at " + head
	if first.Outcome != OutcomeNoPush || first.Commit != head || first.Summary != summary || len(first.Findings) == 0 || first.Findings[0] != note {
		t.Fatalf("the first card's result = %+v; want no_push at the start %s with %q first, which the workflow closes into a successor", first, head, note)
	}
	second, head := run(t, successorObjective(t, first.Findings))
	want := "This card continues work an earlier card left over its line bound, and its session ended over the bound again: " +
		"350 changed lines against the card's 300-line bound, on factory/t2 at " + head + ". Cut the work into cards that each fit the bound. No further successor is filed."
	if second.Outcome != OutcomeEscalate || second.Reason != want {
		t.Fatalf("the successor's result = %+v, want the escalation %q", second, want)
	}
}

// Once the bundle is in factoryd's hands the pod's grace no longer bounds
// its push: a slot held until the worker has served the bundle and the ask's
// deadline has passed delays the push past that deadline, and the push then
// lands and the result reads its head.
func TestOverBoundBundleInHandOutlivesThePodsGrace(t *testing.T) {
	runner, _, serve := wipRig(t, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte(strings.Repeat("b\n", 350)), 0o644)
	})
	handOver := 3 * time.Second
	runner.grace = 5200 * time.Millisecond
	runner.askMargin = runner.grace - handOver
	runner.stopWait = 20 * time.Second
	runner.tick = 20 * time.Millisecond
	setLimits(runner, func(l *policy.Limits) { l.AgentTime = 300 * time.Millisecond })
	interimSlot <- struct{}{}
	runner.kube.(*fakeKube).onCreatePod = func() {
		go func() {
			for !slices.Contains(serve.order.all(), "wip") {
				time.Sleep(10 * time.Millisecond)
			}
			// the ask began after the stop, so its deadline is past this far on
			time.Sleep(handOver)
			<-interimSlot
		}()
	}
	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		envLine(harness.Event{Kind: harness.EventModelCall, Time: time.Now()})+"\n"+sigtermLogs+pushRefusedOverTheBound()+
			overBoundLine(false, "push failed: "+ErrPushOverBound.Error(), 50, 300))
	if err != nil || res.Outcome != OutcomeWallClock {
		t.Fatalf("result = (%+v, %v), want a wall-clock stop", res, err)
	}
	tip := wipRun(t, "-C", serve.fork, "rev-parse", "refs/heads/factory/t2")
	if want := overBoundNote + " factory/t2 at " + tip; tip == serve.base || res.Commit != tip || len(res.Findings) == 0 || res.Findings[0] != want {
		t.Fatalf("branch %s, commit %q, findings %q; want the work pushed after the slot came free and %q first", tip, res.Commit, res.Findings, want)
	}
}

// A check-in's interim push may take minutes: when the newer attempt took
// the session meanwhile, the stale attempt sends the push's refusal to no
// pod. Its owner checks are onTrip's and the one before the message.
func TestStaleAttemptSendsNoInterimRefusal(t *testing.T) {
	ci := func(body string) func(dir string) {
		return func(dir string) {
			os.MkdirAll(filepath.Join(dir, ".forgejo", "workflows"), 0o755)
			os.WriteFile(filepath.Join(dir, ".forgejo", "workflows", "ci.yml"), []byte(body), 0o644)
		}
	}
	runner, _, serve := wipRig(t, ci("gate: true\n"), ci("gate: false\n"))
	chat := &scriptedChat{answers: []CheckinResponse{wipGoOn}}
	runner.Checkin = chat
	runner.store = &takeAtStore{Store: runner.store, n: 2}
	_, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil, commands(0, 24)+hangLogs)
	var app *temporal.ApplicationError
	if !errors.As(err, &app) || app.Message() != errSuperseded.Error() {
		t.Fatalf("err = %v, want the session left to the newer attempt", err)
	}
	serve.mu.Lock()
	defer serve.mu.Unlock()
	if len(serve.commits) != 1 || len(serve.msgs) != 0 || chat.calls != 0 {
		t.Fatalf("WIPs shipped %d, messages %q, check-in calls %d; want the refused push and nothing after it", len(serve.commits), serve.msgs, chat.calls)
	}
}

// commitRig is wipRig for the interim pushes the agent's commits start:
// the session loop ticks every 20 ms and commitPushGap is gap.
func commitRig(t *testing.T, gap time.Duration, base func(dir string), edits ...func(dir string)) (*Runner, *fakeObjectStore, *wipServe) {
	t.Helper()
	runner, objects, serve := wipRig(t, base, edits...)
	runner.store = &tickSpy{Store: runner.store}
	runner.tick = 20 * time.Millisecond
	old := commitPushGap
	commitPushGap = gap
	t.Cleanup(func() { commitPushGap = old })
	return runner, objects, serve
}

// checkpointLine is the worker's checkpoint that shows head, "" for a HEAD
// that is no commit to keep.
func checkpointLine(head string) string {
	return envLine(harness.Event{Kind: harness.EventCheckpoint, Time: time.Now(), Detail: map[string]any{
		"diff": map[string]any{"files": 1, "insertions": 1, "deletions": 0}, "head": head}}) + "\n"
}

// agentHead is the id of the agent's n-th commit as a checkpoint names it.
func agentHead(n int) string { return strings.Repeat(strconv.Itoa(n), 40) }

// eventually waits up to 10 s for cond, the test's failure when it never
// holds.
func eventually(t *testing.T, what string, cond func() bool) bool {
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Errorf("%s did not come within 10 s", what)
			return false
		}
	}
	return true
}

// awaitThen waits for cond, then runs then and opens the log's gate: the
// session reads on past gateLogs.
func awaitThen(t *testing.T, r *Runner, what string, cond func() bool, then func()) {
	t.Helper()
	gate := r.kube.(*fakeKube).gate
	go func() {
		defer close(gate)
		if eventually(t, what, cond) && then != nil {
			then()
		}
	}()
}

// shipped are the WIP commits the pod has answered, in order.
func shipped(serve *wipServe) []string {
	serve.mu.Lock()
	defer serve.mu.Unlock()
	return slices.Clone(serve.commits)
}

// forkTip is the task branch's head on the fork.
func forkTip(serve *wipServe) string {
	tip, _ := wipGitRun(serve.fork, nil, "rev-parse", "refs/heads/factory/t2")
	return tip
}

// wipAsks counts the /wip asks the pod has seen arrive.
func wipAsks(serve *wipServe) int { return int(serve.arrived.Load()) }

// tickSpy counts the session loop's ticks: each reads the live row first,
// and tries a commit's push last.
type tickSpy struct {
	Store
	n atomic.Int64
}

func (s *tickSpy) LiveSession(ctx context.Context, taskID string) (LiveSession, bool, error) {
	s.n.Add(1)
	return s.Store.LiveSession(ctx, taskID)
}

// liveRow reads the live row past the tick spy, which counts the session's
// reads alone.
func liveRow(r *Runner) (LiveSession, bool, error) {
	st := r.store
	if spy, ok := st.(*tickSpy); ok {
		st = spy.Store
	}
	return st.LiveSession(context.Background(), "t2")
}

// awaitTicks waits until n more ticks of the session loop have run whole.
func awaitTicks(t *testing.T, r *Runner, n int64) {
	t.Helper()
	spy := r.store.(*tickSpy)
	from := spy.n.Load()
	eventually(t, fmt.Sprintf("%d ticks", n), func() bool { return spy.n.Load() > from+n })
}

// yieldHold holds the pod's first ask, a commit's, until begun says the push
// that takes the session's work began, then until that push's own ask comes
// or 2 s pass, and answers it with status (0 for the fake's own). alone
// says whether the second ask came only once the first was answered. The
// yield waits an hour for the held answer, so no load decides the order.
func yieldHold(t *testing.T, serve *wipServe, begun func() bool, status int) (alone func() bool) {
	old := commitYieldWait
	commitYieldWait = time.Hour
	t.Cleanup(func() { commitYieldWait = old })
	var answered, overlapped atomic.Bool
	serve.hold = func(i int) int {
		switch i {
		case 0:
			eventually(t, "the push that takes the work", begun)
			for deadline := time.Now().Add(2 * time.Second); wipAsks(serve) < 2 && time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
			}
			answered.Store(true)
			return status
		case 1:
			overlapped.Store(!answered.Load())
		}
		return 0
	}
	return func() bool { return !overlapped.Load() }
}

// linesRead is the log lines the session has read, as its row records them.
func linesRead(r *Runner) int {
	l, ok, _ := liveRow(r)
	if !ok {
		return 0
	}
	return l.Lines
}

// lockedLog collects factoryd's log for a test that reads it while the
// session runs.
type lockedLog struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedLog) has(s string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Contains(l.b.String(), s)
}

func tapLog(t *testing.T) *lockedLog {
	l := &lockedLog{}
	old := log.Writer()
	log.SetOutput(l)
	t.Cleanup(func() { log.SetOutput(old) })
	return l
}

// The agent's commit is its own word that the work is worth keeping: the
// checkpoint that shows its HEAD past the session's start starts one
// interim push at once, no check-in needed, and it lands factoryd's own
// commit of the shipped tree on the start. The same HEAD again starts
// none, though no gap holds it.
func TestAnAgentsCommitStartsOneInterimPush(t *testing.T) {
	runner, objects, serve := commitRig(t, 0, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	head := agentHead(1)
	awaitThen(t, runner, "the commit's push", func() bool { return wipSteps(t, objects, "t2", "wip_pushed") == 1 },
		func() { awaitTicks(t, runner, 5) }) // of the same HEAD

	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		checkpointLine(head)+checkpointLine(head)+gateLogs+checkpointLine(head)+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
	if err != nil || res.Outcome != OutcomePushed || res.Commit != "c1" {
		t.Fatalf("result = (%+v, %v), want the session's own pushed end", res, err)
	}
	if n := wipAsks(serve); n != 1 {
		t.Fatalf("the pod saw %d /wip asks, want one for the one new HEAD", n)
	}
	tip := forkTip(serve)
	if got := wipRun(t, "-C", serve.fork, "rev-list", "--parents", "-n", "1", tip); got != tip+" "+serve.base {
		t.Fatalf("the landed head's parents = %q, want factoryd's commit on the start %s", got, serve.base)
	}
	if got := wipRun(t, "-C", serve.fork, "log", "-1", "--format=%ce", tip); got != wipEmail {
		t.Fatalf("the landed head's committer = %q, want the interim push's %s", got, wipEmail)
	}
	if got := wipRun(t, "-C", serve.fork, "show", tip+":b.txt"); got != "one" {
		t.Fatalf("the landed b.txt = %q, want the shipped one", got)
	}
	if n := wipSteps(t, objects, "t2", "wip_pushed"); n != 1 {
		t.Fatalf("wip_pushed steps = %d, want the one push", n)
	}
	if step := timelineStep(t, objects, "t2", "wip_pushed"); step["commit"] != tip {
		t.Fatalf("the wip_pushed step = %v, want the landed head %s", step, tip)
	}
}

// A second commit inside the gap after the first commit's push waits out
// the gap and is pushed then, replacing the tip: the branch holds one
// commit past the start, the second commit's tree. The first push starts
// after the pod was made, so the second ask comes at least the gap after
// that.
func TestASecondCommitInsideTheGapIsPushedAfterIt(t *testing.T) {
	const gap = 500 * time.Millisecond
	runner, objects, serve := commitRig(t, gap, nil,
		func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644) },
		func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\ntwo\n"), 0o644) })
	var made time.Time
	runner.kube.(*fakeKube).onCreatePod = func() { made = time.Now() }
	awaitThen(t, runner, "the second commit's push", func() bool { return wipSteps(t, objects, "t2", "wip_pushed") == 2 }, nil)

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		checkpointLine(agentHead(1))+checkpointLine(agentHead(2))+gateLogs+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	serve.mu.Lock()
	asked := slices.Clone(serve.asked)
	serve.mu.Unlock()
	if len(asked) != 2 {
		t.Fatalf("the pod saw %d /wip asks, want one per commit", len(asked))
	}
	if after := asked[1].Sub(made); after < gap {
		t.Fatalf("the second ask came %s after the pod was made, want at least the %s gap", after, gap)
	}
	tip := forkTip(serve)
	if got := wipRun(t, "-C", serve.fork, "show", tip+":b.txt"); got != "one\ntwo" {
		t.Fatalf("the landed b.txt = %q, want the second commit's", got)
	}
	if got := wipRun(t, "-C", serve.fork, "rev-list", "--count", serve.base+".."+tip); got != "1" {
		t.Fatalf("commits past the start = %s, want the one WIP: each push replaces the tip", got)
	}
}

// A checkout of main, an older commit or a rebase's step is no commit to
// keep: the worker's checkpoint names no HEAD, and a HEAD it named before
// and that waits out the gap is not pushed then.
func TestAHeadTheWorkerNoLongerNamesIsNotPushed(t *testing.T) {
	runner, objects, serve := commitRig(t, 100*time.Millisecond, nil,
		func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644) },
		func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("main\n"), 0o644) })
	// the first push ends only once the session read all three checkpoints
	serve.hold = func(i int) int {
		if i == 0 {
			eventually(t, "the three checkpoints read", func() bool { return linesRead(runner) >= 3 })
		}
		return 0
	}
	awaitThen(t, runner, "the first commit's push", func() bool { return wipSteps(t, objects, "t2", "wip_pushed") == 1 },
		func() { awaitTicks(t, runner, 10) }) // five gaps and more

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		checkpointLine(agentHead(1))+checkpointLine(agentHead(2))+checkpointLine("")+gateLogs+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	if n := wipAsks(serve); n != 1 {
		t.Fatalf("the pod saw %d /wip asks, want the first commit's alone", n)
	}
	if got := wipRun(t, "-C", serve.fork, "show", forkTip(serve)+":b.txt"); got != "one" {
		t.Fatalf("the landed b.txt = %q, want the first commit's", got)
	}
}

// interimSlot taken by another session's push costs a commit's push no
// wait. Taken before the ask, the session asks the pod nothing while it is
// taken and pushes once it is free. Taken while the ask runs, the push
// drops the bundle it got, records nothing, and asks again once the slot
// is free and the gap is over: with no gap at once, with a gap not before
// it, so a contended slot does not have the pod stage its work at every
// tick.
func TestACommitsPushSkipsATakenSlot(t *testing.T) {
	for _, tc := range []struct {
		name         string
		duringTheAsk bool
		gap          time.Duration
		// asks while the slot was taken and in all, and the file landed
		asks, all int
		file      string
	}{
		{name: "taken-before-the-ask", asks: 0, all: 1, file: "one"},
		{name: "taken-during-the-ask", duringTheAsk: true, asks: 1, all: 2, file: "one\ntwo"},
		{name: "taken-during-the-ask-inside-the-gap", duringTheAsk: true, gap: time.Hour, asks: 1, all: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner, objects, serve := commitRig(t, tc.gap, nil,
				func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644) },
				func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\ntwo\n"), 0o644) })
			held := true
			t.Cleanup(func() {
				if held {
					<-interimSlot
				}
			})
			logs := tapLog(t)
			if tc.duringTheAsk {
				serve.hold = func(i int) int {
					if i == 0 {
						interimSlot <- struct{}{}
					}
					return 0
				}
			} else {
				interimSlot <- struct{}{}
			}
			asks := -1
			taken := func() bool {
				if tc.duringTheAsk {
					return logs.has("found the slot taken")
				}
				return linesRead(runner) >= 1
			}
			awaitThen(t, runner, "the slot's taking", taken, func() {
				awaitTicks(t, runner, 5) // while it is taken
				asks = wipAsks(serve)
				held = false
				<-interimSlot
				if tc.file != "" {
					eventually(t, "the push after the slot is free", func() bool { return wipSteps(t, objects, "t2", "wip_pushed") == 1 })
				} else {
					awaitTicks(t, runner, 5) // with the slot free
				}
			})

			if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
				checkpointLine(agentHead(1))+gateLogs+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
				t.Fatal(err)
			}
			if asks != tc.asks || wipAsks(serve) != tc.all {
				t.Fatalf("/wip asks = %d while the slot was taken and %d in all, want %d and %d", asks, wipAsks(serve), tc.asks, tc.all)
			}
			if n := wipSteps(t, objects, "t2", "wip_push_failed"); n != 0 {
				t.Fatalf("wip_push_failed steps = %d, want none: no push waited for the slot; timeline %s", n, objGet(objects, "sessions/t2/timeline.jsonl"))
			}
			if tc.file == "" {
				if tip := forkTip(serve); tip != serve.base {
					t.Fatalf("task branch = %s, want the start: the dropped work is asked for again after the gap", tip)
				}
				return
			}
			if got := wipRun(t, "-C", serve.fork, "show", forkTip(serve)+":b.txt"); got != tc.file {
				t.Fatalf("the landed b.txt = %q, want %q", got, tc.file)
			}
		})
	}
}

// A commit's push the push rules refuse is the interim push's to
// tolerate: recorded as every refusal, the session runs on to its own
// end, and the same HEAD is not pushed again, at the next tick or the next
// checkpoint.
func TestARefusedCommitPushRunsOnAndIsNotRetried(t *testing.T) {
	ci := func(body string) func(dir string) {
		return func(dir string) {
			os.MkdirAll(filepath.Join(dir, ".forgejo", "workflows"), 0o755)
			os.WriteFile(filepath.Join(dir, ".forgejo", "workflows", "ci.yml"), []byte(body), 0o644)
		}
	}
	runner, objects, serve := commitRig(t, 0, ci("gate: true\n"), ci("gate: false\n"), ci("gate: false\n"))
	head := agentHead(1)
	awaitThen(t, runner, "the refusal", func() bool { return wipSteps(t, objects, "t2", "wip_push_failed") == 1 },
		func() { awaitTicks(t, runner, 5) }) // of the same HEAD

	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		checkpointLine(head)+gateLogs+checkpointLine(head)+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
	if err != nil || res.Outcome != OutcomePushed || res.Commit != "c1" {
		t.Fatalf("result = (%+v, %v), want the session's own end after the refusal", res, err)
	}
	if n := wipAsks(serve); n != 1 {
		t.Fatalf("the pod saw %d /wip asks, want the one refused", n)
	}
	step := timelineStep(t, objects, "t2", "wip_push_failed")
	if want := "refusing to push: .forgejo/ differs from the base"; step["at"] != "push" || !strings.Contains(fmt.Sprint(step["error"]), want) {
		t.Fatalf("the wip_push_failed step = %v, want the rule's refusal at the push", step)
	}
	if n := wipSteps(t, objects, "t2", "wip_pushed"); n != 0 {
		t.Fatalf("wip_pushed steps = %d, want none", n)
	}
	if tip := forkTip(serve); tip != serve.base {
		t.Fatalf("task branch = %s, want the start alone", tip)
	}
}

// An ask that failed, not its work, is asked again after the gap, three
// asks of one HEAD in all, each failure recorded; a refusal is not (above).
func TestAFailedCommitAskIsAskedAgainAtMostThreeTimes(t *testing.T) {
	runner, objects, serve := commitRig(t, 0, nil)
	serve.wipStatus = http.StatusBadGateway
	awaitThen(t, runner, "three failed asks", func() bool { return wipSteps(t, objects, "t2", "wip_push_failed") == 3 },
		func() { awaitTicks(t, runner, 5) }) // after the third

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		checkpointLine(agentHead(1))+gateLogs+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	if n := wipAsks(serve); n != 3 {
		t.Fatalf("the pod saw %d /wip asks, want three of the one HEAD", n)
	}
	if step := timelineStep(t, objects, "t2", "wip_push_failed"); step["at"] != "ask" {
		t.Fatalf("the wip_push_failed step = %v, want the ask's", step)
	}
}

// The end push is the session's last word on the task branch: a commit's
// push whose ask comes back after the end push asked for its token lands
// nothing and records nothing, since its work is the end push's.
func TestACommitsPushTheEndPushOvertookLandsNothing(t *testing.T) {
	runner, objects, serve := commitRig(t, 0, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	kube := runner.kube.(*fakeKube)
	logs := tapLog(t)
	serve.hold = func(int) int {
		eventually(t, "the end push's token", func() bool { return slices.Contains(serve.order.all(), "push") })
		return 0
	}
	awaitThen(t, runner, "the commit's ask", func() bool { return wipAsks(serve) == 1 }, nil)
	// the worker pushes once the commit's push dropped its work
	go func() {
		eventually(t, "the dropped work", func() bool { return logs.has("drops its work") })
		kube.takeToken.Do(func() { close(kube.tokenTaken) })
	}()

	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		checkpointLine(agentHead(1))+gateLogs+pushRequestLine("c1")+"\n"+tokenLogs+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
	if err != nil || res.Outcome != OutcomePushed || res.Commit != "c1" {
		t.Fatalf("result = (%+v, %v), want the session's own pushed end", res, err)
	}
	serve.mu.Lock()
	shipped := len(serve.commits)
	serve.mu.Unlock()
	if shipped != 1 {
		t.Fatalf("the pod shipped %d WIPs, want the one the end push overtook", shipped)
	}
	if n, failed := wipSteps(t, objects, "t2", "wip_pushed"), wipSteps(t, objects, "t2", "wip_push_failed"); n != 0 || failed != 0 {
		t.Fatalf("wip_pushed = %d, wip_push_failed = %d; want neither: the shipped work is dropped", n, failed)
	}
	if tip := forkTip(serve); tip != serve.base {
		t.Fatalf("task branch = %s, want the start: no interim push after the end push began", tip)
	}
}

// An interim push replaces only the head the session's interim pushes last
// landed, else its start: a branch another push moved since, the session's
// end push landing first among them, keeps that push's commit, and a
// branch deleted since is not made again.
func TestAnInterimPushLeavesABranchAnotherPushMoved(t *testing.T) {
	runner, objects, serve := wipRig(t, nil,
		func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644) },
		func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\ntwo\n"), 0o644) })
	os.WriteFile(filepath.Join(serve.seed, "e.txt"), []byte("end\n"), 0o644)
	end := wipCommit(t, serve.seed, "the end push's commit")
	wipRun(t, "-C", serve.seed, "push", "-q", "-f", serve.fork, end+":refs/heads/factory/t2")
	runner.kube.(*fakeKube).pods["ns/pod"] = &fakePod{ns: "ns", name: "pod", phase: "Running"}
	spec := sessionSpec{id: "s-1", startRef: serve.base, repo: Repo{Owner: "sf", Name: "repo"}, messageToken: "tok", landed: &wipTip{}}

	out := runner.interimPush(context.Background(), supervisedTask("t2"), spec, "ns", "pod", nil)
	want := fmt.Sprintf("the task branch moved: the task branch is at %s, not at %s, this session's last push: nothing is pushed", end, serve.base)
	if out.head != "" || out.unpushed != want || out.refusal != "" {
		t.Fatalf("outcome = %+v, want no push and %q", out, want)
	}
	if tip := forkTip(serve); tip != end {
		t.Fatalf("task branch = %s, want the end push's %s", tip, end)
	}
	if step := timelineStep(t, objects, "t2", "wip_push_failed"); step["at"] != "push" || step["error"] != want {
		t.Fatalf("the wip_push_failed step = %v, want the moved branch at the push", step)
	}
	if spec.landed.get() != "" {
		t.Fatalf("landed = %q, want none", spec.landed.get())
	}

	// a branch gone after the session landed a push is no first push
	wipRun(t, "-C", serve.fork, "update-ref", "-d", "refs/heads/factory/t2")
	spec.landed.set(end)
	out = runner.interimPush(context.Background(), supervisedTask("t2"), spec, "ns", "pod", nil)
	if want := "the task branch moved: the task branch is gone, not at " + end + ", this session's last push: nothing is pushed"; out.head != "" || out.unpushed != want {
		t.Fatalf("outcome = %+v, want no push and %q", out, want)
	}
	if tip := forkTip(serve); tip != "" {
		t.Fatalf("task branch = %q, want none", tip)
	}
}

// A line-bound refusal of the end push while a commit's push asks the pod:
// factoryd's own ask waits for the commit's answer, the pod holds the
// commit's ask back (its run is over), which costs no record, and
// factoryd's own ask lands the finished work.
func TestAnOverBoundEndWithACommitsAskInFlightLandsTheFinishedWork(t *testing.T) {
	runner, objects, serve := commitRig(t, 0, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte(strings.Repeat("b\n", 350)), 0o644)
	})
	// the log follower hands the refusal to factoryd's handler once the gate
	// opens
	gate := runner.kube.(*fakeKube).gate
	alone := yieldHold(t, serve, func() bool {
		select {
		case <-gate:
			return true
		default:
			return false
		}
	}, http.StatusServiceUnavailable)
	awaitThen(t, runner, "the commit's ask", func() bool { return wipAsks(serve) == 1 }, nil)

	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		checkpointLine(agentHead(1))+gateLogs+pushRefusedOverTheBound()+overBoundLine(false, "push failed: "+ErrPushOverBound.Error(), 50, 300))
	if err != nil {
		t.Fatal(err)
	}
	tip := forkTip(serve)
	if want := overBoundNote + " factory/t2 at " + tip; tip == serve.base || res.Commit != tip || len(res.Findings) == 0 || res.Findings[0] != want {
		t.Fatalf("result = %+v, branch at %s; want the finished work landed and named", res, tip)
	}
	if n, failed := wipSteps(t, objects, "t2", "wip_pushed"), wipSteps(t, objects, "t2", "wip_push_failed"); n != 1 || failed != 0 {
		t.Fatalf("wip_pushed = %d, wip_push_failed = %d; want the finished work's push alone", n, failed)
	}
	if n := wipAsks(serve); n != 2 || !alone() {
		t.Fatalf("the pod saw %d /wip asks, factoryd's own alone %v; want it after the commit's answer", n, alone())
	}
}

// A check-in and a commit's push take turns. One that landed is the head
// the check-in's push leases on. One whose ask the pod answers as the
// check-in begins is answered first: the check-in's own ask waits for it,
// and the check-in's push is the tip, with nothing recorded as failed.
func TestACheckinAndACommitsPushTakeTurns(t *testing.T) {
	for _, during := range []bool{false, true} {
		t.Run(fmt.Sprint("during-the-ask=", during), func(t *testing.T) {
			runner, objects, serve := commitRig(t, time.Hour, nil,
				func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644) },
				func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\ntwo\n"), 0o644) })
			chat := &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
			runner.Checkin = chat
			alone := func() bool { return true }
			if during {
				alone = yieldHold(t, serve, func() bool { return linesRead(runner) >= 25 }, 0)
				close(runner.kube.(*fakeKube).gate)
			} else {
				awaitThen(t, runner, "the commit's push", func() bool { return wipSteps(t, objects, "t2", "wip_pushed") == 1 }, nil)
			}

			res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
				checkpointLine(agentHead(1))+gateLogs+commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
			if err != nil || res.Outcome != OutcomePushed || chat.calls != 1 {
				t.Fatalf("result = (%+v, %v) after %d conversations, want the session's own end after one check-in", res, err, chat.calls)
			}
			if !alone() {
				t.Fatal("the check-in asked the pod while the commit's ask ran, want it to wait for the commit's answer")
			}
			if n := wipSteps(t, objects, "t2", "wip_push_failed"); n != 0 {
				t.Fatalf("wip_push_failed steps = %d, want none; timeline %s", n, objGet(objects, "sessions/t2/timeline.jsonl"))
			}
			order := serve.order.all()
			if i := slices.Index(order, "checkin"); i < 1 || order[i-1] != "wip" {
				t.Fatalf("the run's order = %q, want the check-in's own ask right before its conversation", order)
			}
			checkins := shipped(serve)[1]
			if got, want := wipRun(t, "-C", serve.fork, "rev-parse", forkTip(serve)+"^{tree}"), wipRun(t, "-C", serve.seed, "rev-parse", checkins+"^{tree}"); got != want {
				t.Fatalf("the tip's tree = %s, want the check-in's shipped tree %s", got, want)
			}
			tip := forkTip(serve)
			if step := timelineStep(t, objects, "t2", "wip_pushed"); step["commit"] != tip {
				t.Fatalf("the last wip_pushed step = %v, want the branch's tip %s", step, tip)
			}
			if got := wipRun(t, "-C", serve.fork, "rev-list", "--parents", "-n", "1", tip); got != tip+" "+serve.base {
				t.Fatalf("the tip's parents = %q, want the start", got)
			}
		})
	}
}

// The pod the node's memory guard killed after a commit's push landed
// lost only what came after it: the result's commit is the pushed head,
// the next session's handover names it as the last push, and the next
// session starts from it, an interim commit.
func TestAPodDeathAfterACommitsPushKeepsTheCommit(t *testing.T) {
	runner, objects, serve := commitRig(t, 0, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	kube := runner.kube.(*fakeKube)
	kube.nodeStates = map[string]NodeState{"sf-1": {Name: "sf-1", BootID: "b-1", Ready: true}}
	kube.onCreatePod = func() {
		p := kube.podOrder[len(kube.podOrder)-1]
		p.uid, p.node = deathUID, "sf-1"
		p.containers = []ContainerState{{Name: "clone", State: "terminated", Reason: "Completed"}, {Name: "worker", State: "terminated", Reason: "Error", ExitCode: 137}}
	}
	// the guard's kill comes when the death is read, inside the pod's life
	at := sync.OnceValue(time.Now)
	kernel := &scriptedKernel{kills: func(int) []KernelKill {
		return []KernelKill{{Source: "guard", Node: "sf-1", PodUID: deathUID, At: at(), Seq: 711}}
	}}
	runner.cfg.Cluster, runner.cfg.Kernel, runner.deathWait = newFakeClusterStore(), kernel, 200*time.Millisecond
	awaitThen(t, runner, "the commit's push", func() bool { return wipSteps(t, objects, "t2", "wip_pushed") == 1 }, nil)

	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil, checkpointLine(agentHead(1))+gateLogs)
	if err != nil {
		t.Fatal(err)
	}
	tip := forkTip(serve)
	if tip == serve.base || res.Outcome != OutcomePlatformKilled || res.Commit != tip {
		t.Fatalf("result = %+v, branch at %s; want platform_killed with the commit's pushed head as its commit", res, tip)
	}
	if want := "Work after the last push, commit " + tip[:7] + ", is lost."; res.Death == nil || len(res.Death.Lines) != 1 || !strings.Contains(res.Death.Lines[0], want) {
		t.Fatalf("death = %+v, want its line to say %q", res.Death, want)
	}

	// Forgejo answers the fork's branch head and its committer as git holds
	// them
	serve.hub.mu.Lock()
	serve.hub.branches = map[string]string{"factory/t2": tip}
	serve.hub.committers = map[string]string{tip: wipRun(t, "-C", serve.fork, "log", "-1", "--format=%ce", tip)}
	serve.hub.parents = map[string]string{tip: serve.base}
	serve.hub.mu.Unlock()
	kube.onCreatePod = nil
	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 2, Model: "m", ParentSessionID: res.SessionID}, nil,
		pushedLine("c2")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	if env := podEnv(kube.podAt(1)); env["REPO_SHA"] != tip || env["START_WIP"] != "1" {
		t.Fatalf("the next session's REPO_SHA = %q, START_WIP = %q; want the pushed head %s, an interim commit", env["REPO_SHA"], env["START_WIP"], tip)
	}
}

// An ask of the pod that the pod held back (503), or that the session's end
// cut, records nothing and is no failed ask; one that failed records its
// failure and is.
func TestACommitsAskHeldBackOrCutRecordsNothing(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		cut      bool
		unpushed string
		failed   bool
	}{
		{name: "held-back", status: http.StatusServiceUnavailable, unpushed: "held back"},
		{name: "cut", cut: true, unpushed: "the ask was cut"},
		{name: "failed", status: http.StatusBadGateway, unpushed: "the ask of the pod failed: worker answered 502: held back", failed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runner, objects, serve := wipRig(t, nil, func(dir string) {
				os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
			})
			runner.kube.(*fakeKube).pods["ns/pod"] = &fakePod{ns: "ns", name: "pod", phase: "Running"}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			answered := make(chan struct{})
			defer close(answered)
			serve.hold = func(int) int {
				if tc.cut {
					cancel()
					<-answered
				}
				return tc.status
			}
			spec := sessionSpec{id: "s-1", startRef: serve.base, repo: Repo{Owner: "sf", Name: "repo"}, messageToken: "tok"}
			_, bundle, out := runner.askWip(ctx, supervisedTask("t2"), spec, "ns", "pod", nil, true)
			if bundle != "" || out.unpushed != tc.unpushed || out.askFailed != tc.failed || out.refusal != "" {
				t.Fatalf("ask = (%q, %+v), want no bundle, unpushed %q and askFailed %v", bundle, out, tc.unpushed, tc.failed)
			}
			if n := wipSteps(t, objects, "t2", "wip_push_failed"); n != map[bool]int{false: 0, true: 1}[tc.failed] {
				t.Fatalf("wip_push_failed steps = %d, want one for a failed ask alone", n)
			}
		})
	}
}

// The cheap cap's climb switches the session's model on the session loop
// while a commit's push waits for the pod's answer: the push reads its own
// copy of the session, which the race detector holds it to, and lands.
func TestACommitsPushRunsBesideAClimb(t *testing.T) {
	runner, objects, serve := commitRig(t, 0, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	runner.cheapCap = 50 * time.Millisecond
	serve.hold = func(int) int {
		eventually(t, "the climb", func() bool { return wipSteps(t, objects, "t2", "model_switched") == 1 })
		return 0
	}
	awaitThen(t, runner, "the commit's push", func() bool { return wipSteps(t, objects, "t2", "wip_pushed") == 1 }, nil)

	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "factory/small"}, nil,
		checkpointLine(agentHead(1))+gateLogs+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
	if err != nil || res.Outcome != OutcomePushed || res.Model != "factory/big" {
		t.Fatalf("result = (%+v, %v), want the push on the stronger model", res, err)
	}
	if tip := forkTip(serve); tip == serve.base {
		t.Fatal("the task branch holds the start alone, want the commit's push")
	}
}

// A pod that holds its work back, its HEAD briefly off the branch, is
// asked again for the same HEAD after the gap, and its commit lands then.
func TestAHeldBackCommitIsAskedAgain(t *testing.T) {
	runner, objects, serve := commitRig(t, 0, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	serve.hold = func(i int) int { return map[bool]int{true: http.StatusServiceUnavailable}[i == 0] }
	awaitThen(t, runner, "the commit's push", func() bool { return wipSteps(t, objects, "t2", "wip_pushed") == 1 }, nil)

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		checkpointLine(agentHead(1))+gateLogs+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	if n, failed := wipAsks(serve), wipSteps(t, objects, "t2", "wip_push_failed"); n != 2 || failed != 0 {
		t.Fatalf("/wip asks = %d, wip_push_failed = %d; want the held-back ask and the one that landed, nothing failed", n, failed)
	}
}

// restartRig runs a session whose commit's interim push lands (none with
// land false), detaches it as a stopping factoryd does, and has Forgejo's
// API answer the fork as git holds it, as the next factoryd reads it. The
// pod's log goes on with rest after gateLogs, which the reattached session
// reads once the test opens the gate. It answers the session's id and the
// branch's head at the restart.
func restartRig(t *testing.T, runner *Runner, objects *fakeObjectStore, serve *wipServe, land bool, rest string) (string, string) {
	t.Helper()
	// a checkpoint with no commit to keep is a line the session reads
	head := map[bool]string{true: agentHead(1)}[land]
	body := checkpointLine(head) + gateLogs + rest
	stop := make(chan struct{})
	go func() {
		defer close(stop)
		eventually(t, "the checkpoint read", func() bool { return linesRead(runner) == 1 })
		if land {
			eventually(t, "the commit's push", func() bool { return wipSteps(t, objects, "t2", "wip_pushed") == 1 })
		}
	}()
	if _, err := runSessionIn(t, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, []string{body}, func(env *testsuite.TestActivityEnvironment) {
		env.SetWorkerStopChannel(stop)
	}); err == nil || !strings.Contains(err.Error(), "factoryd stopping") {
		t.Fatalf("err = %v, want the detach", err)
	}
	l, ok, err := liveRow(runner)
	if err != nil || !ok {
		t.Fatalf("live row = %+v, %v, %v; want the detached session's", l, ok, err)
	}
	tip := forkTip(serve)
	serve.hub.mu.Lock()
	serve.hub.branches = map[string]string{"factory/t2": tip}
	if tip != serve.base {
		serve.hub.committers = map[string]string{tip: wipRun(t, "-C", serve.fork, "log", "-1", "--format=%ce", tip)}
		serve.hub.parents = map[string]string{tip: wipRun(t, "-C", serve.fork, "rev-parse", tip+"^")}
	}
	serve.hub.mu.Unlock()
	return l.SessionID, tip
}

// reattach runs the next factoryd's retry of the detached session.
func reattach(t *testing.T, runner *Runner, session string) (SessionResult, error) {
	t.Helper()
	return runSessionIn(t, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil, func(env *testsuite.TestActivityEnvironment) {
		env.SetHeartbeatDetails(sessionProgress{SessionID: session, Running: true, Events: 1})
	})
}

// A factoryd restart reattaches to a session whose commit's interim push
// had landed. The session's start is the commit its pod was made with, not
// the branch's head the push moved, and that head is the session's last
// push: a check-in's interim push and a commit's push land on it, and the
// end push's commit is still the result.
func TestARestartKeepsTheSessionsStartAndItsLandedPush(t *testing.T) {
	ships := []func(dir string){
		func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644) },
		func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\ntwo\n"), 0o644) },
	}
	t.Run("a check-in's push", func(t *testing.T) {
		runner, objects, serve := commitRig(t, time.Hour, nil, ships...)
		runner.Checkin = &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
		session, landed := restartRig(t, runner, objects, serve, true, commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
		close(runner.kube.(*fakeKube).gate)
		res, err := reattach(t, runner, session)
		if err != nil || res.Outcome != OutcomePushed || res.Commit != "c1" {
			t.Fatalf("result = (%+v, %v), want the session's own end", res, err)
		}
		tip := forkTip(serve)
		if n, failed := wipSteps(t, objects, "t2", "wip_pushed"), wipSteps(t, objects, "t2", "wip_push_failed"); n != 2 || failed != 0 || tip == landed {
			t.Fatalf("wip_pushed = %d, wip_push_failed = %d, tip %s; want the check-in's push landed over %s", n, failed, tip, landed)
		}
		if got := wipRun(t, "-C", serve.fork, "rev-list", "--parents", "-n", "1", tip); got != tip+" "+serve.base {
			t.Fatalf("the check-in's head's parents = %q, want the pod's start %s", got, serve.base)
		}
	})
	t.Run("a commit's push", func(t *testing.T) {
		runner, objects, serve := commitRig(t, 0, nil, ships...)
		kube := runner.kube.(*fakeKube)
		session, landed := restartRig(t, runner, objects, serve, true,
			checkpointLine(agentHead(2))+tokenLogs+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
		close(kube.gate)
		go func() {
			eventually(t, "the second commit's push", func() bool { return wipSteps(t, objects, "t2", "wip_pushed") == 2 })
			kube.takeToken.Do(func() { close(kube.tokenTaken) })
		}()
		res, err := reattach(t, runner, session)
		if err != nil || res.Outcome != OutcomePushed || res.Commit != "c1" {
			t.Fatalf("result = (%+v, %v), want the session's own end", res, err)
		}
		tip := forkTip(serve)
		if failed := wipSteps(t, objects, "t2", "wip_push_failed"); failed != 0 || tip == landed {
			t.Fatalf("wip_push_failed = %d, tip %s; want the commit's push landed over %s; timeline %s", failed, tip, landed, objGet(objects, "sessions/t2/timeline.jsonl"))
		}
		if got := wipRun(t, "-C", serve.fork, "show", tip+":b.txt"); got != "one\ntwo" {
			t.Fatalf("the landed b.txt = %q, want the second commit's", got)
		}
	})
	t.Run("the end push", func(t *testing.T) {
		runner, objects, serve := commitRig(t, 0, nil, ships...)
		kube := runner.kube.(*fakeKube)
		logs := tapLog(t)
		session, landed := restartRig(t, runner, objects, serve, true,
			checkpointLine(agentHead(2))+gate2Logs+pushRequestLine("c1")+"\n"+tokenLogs+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
		// the end push asks for its token once the second commit's ask
		// came, which is answered after that, and the worker pushes once
		// that work was dropped
		serve.hold = func(i int) int {
			if i == 1 {
				close(kube.gate2)
				eventually(t, "the end push's token", func() bool { return slices.Contains(serve.order.all(), "push") })
			}
			return 0
		}
		close(kube.gate)
		go func() {
			eventually(t, "the dropped work", func() bool { return logs.has("drops its work") })
			kube.takeToken.Do(func() { close(kube.tokenTaken) })
		}()
		res, err := reattach(t, runner, session)
		if err != nil || res.Outcome != OutcomePushed || res.Commit != "c1" {
			t.Fatalf("result = (%+v, %v), want the end push's commit", res, err)
		}
		if n, tip := wipSteps(t, objects, "t2", "wip_pushed"), forkTip(serve); n != 1 || tip != landed {
			t.Fatalf("wip_pushed = %d, tip %s; want only the push before the restart, %s", n, tip, landed)
		}
	})
}

// A restart after the session's end push landed, its result not yet read:
// the branch's head, which descends from the pod's start and is no interim
// commit, is the session's start, nothing counts as its interim push, and
// the commit's ask after the reattach, which the worker holds back once its
// agent's run is over, records nothing and leaves the end push's commit the
// branch's tip.
func TestARestartAfterTheEndPushLandedKeepsIt(t *testing.T) {
	runner, objects, serve := commitRig(t, 0, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	session, _ := restartRig(t, runner, objects, serve, false, checkpointLine(agentHead(2))+gate2Logs+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
	// the end push began before the restart: the worker holds back the
	// ask a commit starts
	serve.mu.Lock()
	serve.ended = true
	serve.mu.Unlock()
	os.WriteFile(filepath.Join(serve.seed, "e.txt"), []byte("end\n"), 0o644)
	end := wipCommit(t, serve.seed, "the end push's commit")
	wipRun(t, "-C", serve.seed, "push", "-q", "-f", serve.fork, end+":refs/heads/factory/t2")
	serve.hub.mu.Lock()
	serve.hub.branches = map[string]string{"factory/t2": end}
	serve.hub.parents = map[string]string{end: serve.base}
	serve.hub.mu.Unlock()
	kube := runner.kube.(*fakeKube)
	close(kube.gate)
	// the session ends once the commit's ask came
	go func() {
		defer close(kube.gate2)
		eventually(t, "the commit's ask", func() bool { return wipAsks(serve) == 1 })
	}()

	if _, err := reattach(t, runner, session); err != nil {
		t.Fatal(err)
	}
	if tip := forkTip(serve); tip != end {
		t.Fatalf("task branch = %s, want the end push's commit %s", tip, end)
	}
	if n := wipSteps(t, objects, "t2", "wip_pushed"); n != 0 {
		t.Fatalf("wip_pushed = %d, want none over the end push", n)
	}
	if n := wipSteps(t, objects, "t2", "wip_push_failed"); n != 0 {
		t.Fatalf("wip_push_failed = %d, want none: the pod held the commit's ask back", n)
	}
}

// A pod that dies after a restart lost only what came after the push its
// session landed before it: the result's commit is that head, and the next
// session's handover names it.
func TestAPodDeathAfterARestartReportsTheLandedPush(t *testing.T) {
	runner, objects, serve := commitRig(t, time.Hour, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	kube := runner.kube.(*fakeKube)
	kube.nodeStates = map[string]NodeState{"sf-1": {Name: "sf-1", BootID: "b-1", Ready: true}}
	kube.onCreatePod = func() {
		p := kube.podOrder[len(kube.podOrder)-1]
		p.uid, p.node = deathUID, "sf-1"
		p.containers = []ContainerState{{Name: "clone", State: "terminated", Reason: "Completed"}, {Name: "worker", State: "terminated", Reason: "Error", ExitCode: 137}}
	}
	// the guard's kill comes when the death is read, inside the pod's life
	at := sync.OnceValue(time.Now)
	kernel := &scriptedKernel{kills: func(int) []KernelKill {
		return []KernelKill{{Source: "guard", Node: "sf-1", PodUID: deathUID, At: at(), Seq: 711}}
	}}
	runner.cfg.Cluster, runner.cfg.Kernel, runner.deathWait = newFakeClusterStore(), kernel, 200*time.Millisecond
	session, landed := restartRig(t, runner, objects, serve, true, "")
	close(kube.gate)

	res, err := reattach(t, runner, session)
	if err != nil {
		t.Fatal(err)
	}
	if landed == serve.base || res.Outcome != OutcomePlatformKilled || res.Commit != landed {
		t.Fatalf("result = %+v; want platform_killed with the push landed before the restart, %s, as its commit", res, landed)
	}
	if want := "Work after the last push, commit " + landed[:7] + ", is lost."; res.Death == nil || len(res.Death.Lines) != 1 || !strings.Contains(res.Death.Lines[0], want) {
		t.Fatalf("death = %+v, want its line to say %q", res.Death, want)
	}
}

// A restart before the session pushed anything reattaches as before: its
// start is the pod's, nothing counts as landed, and a check-in's push leases
// the branch at that start and lands.
func TestARestartBeforeAnyPushLandsTheCheckinsPush(t *testing.T) {
	runner, objects, serve := commitRig(t, time.Hour, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	runner.Checkin = &wipChat{order: serve.order, answers: []CheckinResponse{wipContinue}}
	session, tip := restartRig(t, runner, objects, serve, false, commands(0, 24)+pushedLine("c1")+"\n"+resultLine(true, "pushed"))
	if tip != serve.base {
		t.Fatalf("branch at the restart = %s, want the start %s", tip, serve.base)
	}
	close(runner.kube.(*fakeKube).gate)
	res, err := reattach(t, runner, session)
	if err != nil || res.Outcome != OutcomePushed || res.Commit != "c1" {
		t.Fatalf("result = (%+v, %v), want the session's own end", res, err)
	}
	tip = forkTip(serve)
	if n, failed := wipSteps(t, objects, "t2", "wip_pushed"), wipSteps(t, objects, "t2", "wip_push_failed"); n != 1 || failed != 0 {
		t.Fatalf("wip_pushed = %d, wip_push_failed = %d; want the check-in's push", n, failed)
	}
	if got := wipRun(t, "-C", serve.fork, "rev-list", "--parents", "-n", "1", tip); got != tip+" "+serve.base {
		t.Fatalf("the check-in's head's parents = %q, want the start %s", got, serve.base)
	}
}

// holdReceivePack has the fork's push of an interim commit wait until
// release closes: landing closes once one waits.
func holdReceivePack(g *forgejoGit) (landing, release chan struct{}) {
	landing, release = make(chan struct{}), make(chan struct{})
	var once sync.Once
	g.hold = func(r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git-receive-pack") {
			once.Do(func() { close(landing) })
			<-release
		}
	}
	return landing, release
}

// A factoryd that stops while a commit's push lands on the fork waits for
// that landing before its session returns: nothing of a returned session
// lands on the branch its next attempt leases. The landing's bound is an
// hour, so the held landing, not the load, decides when it ends.
func TestADetachedSessionWaitsForItsCommitsLanding(t *testing.T) {
	runner, objects, serve := commitRig(t, 0, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	old := commitLandBound
	commitLandBound = time.Hour
	t.Cleanup(func() { commitLandBound = old })
	landing, release := holdReceivePack(serveForgejoGit(t, runner, serve, botLogin))
	close(runner.kube.(*fakeKube).gate)
	stop, returned := make(chan struct{}), make(chan struct{})
	var early atomic.Bool
	go func() {
		<-landing
		close(stop)
		// the session must not return while its landing waits
		select {
		case <-returned:
			early.Store(true)
		case <-time.After(300 * time.Millisecond):
		}
		close(release)
	}()

	_, err := runSessionIn(t, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, []string{checkpointLine(agentHead(1)) + hangLogs}, func(env *testsuite.TestActivityEnvironment) {
		env.SetWorkerStopChannel(stop)
	})
	close(returned)
	if err == nil || !strings.Contains(err.Error(), "factoryd stopping") {
		t.Fatalf("err = %v, want the detach", err)
	}
	if early.Load() {
		t.Fatal("the detached session returned while its commit's push still landed")
	}
	if n := wipSteps(t, objects, "t2", "wip_pushed"); n != 1 {
		t.Fatalf("wip_pushed = %d at the session's return, want the landing done", n)
	}
}

// A commit's push holds the push slot all sessions share for its landing at
// most commitLandBound: a landing that hangs is cut, recorded, and frees
// the slot for another session's stop.
func TestACommitsLandingIsBoundedBelowTheSlotWait(t *testing.T) {
	runner, objects, serve := commitRig(t, time.Hour, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	old := commitLandBound
	commitLandBound = 300 * time.Millisecond
	t.Cleanup(func() { commitLandBound = old })
	_, release := holdReceivePack(serveForgejoGit(t, runner, serve, botLogin))
	t.Cleanup(func() { close(release) })
	awaitThen(t, runner, "the cut landing", func() bool { return wipSteps(t, objects, "t2", "wip_push_failed") == 1 }, nil)

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		checkpointLine(agentHead(1))+gateLogs+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	if step := timelineStep(t, objects, "t2", "wip_push_failed"); step["at"] != "push" {
		t.Fatalf("the wip_push_failed step = %v, want the cut landing at the push", step)
	}
	if n := len(interimSlot); n != 0 {
		t.Fatalf("the slot holds %d, want it free", n)
	}
	if tip := forkTip(serve); tip != serve.base {
		t.Fatalf("task branch = %s, want the start", tip)
	}
}

// A commit's landing runs to commitLandBound from the bundle in hand: the
// ask of the pod before it takes none of it. The bound is an instant while
// the pod stages the work and an hour once it answers, and the work lands.
func TestACommitsLandingBoundStartsWithTheBundleInHand(t *testing.T) {
	runner, objects, serve := commitRig(t, 0, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	old := commitLandBound
	commitLandBound = time.Nanosecond
	t.Cleanup(func() { commitLandBound = old })
	serve.hold = func(int) int {
		commitLandBound = time.Hour
		return 0
	}
	landed := func() bool {
		return wipSteps(t, objects, "t2", "wip_pushed")+wipSteps(t, objects, "t2", "wip_push_failed") == 1
	}
	awaitThen(t, runner, "the commit's landing", landed, nil)

	if _, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		checkpointLine(agentHead(1))+gateLogs+pushedLine("c1")+"\n"+resultLine(true, "pushed")); err != nil {
		t.Fatal(err)
	}
	if n, failed := wipSteps(t, objects, "t2", "wip_pushed"), wipSteps(t, objects, "t2", "wip_push_failed"); n != 1 || failed != 0 {
		t.Fatalf("wip_pushed = %d, wip_push_failed = %d; want the landing within the bound it took with the bundle", n, failed)
	}
}

// A line-bound refusal of a session that added nothing to its start, after
// its commit's push landed: the work on the branch is the push it landed,
// which the result names.
func TestAnOverBoundEndWithNothingNewNamesTheLandedPush(t *testing.T) {
	runner, objects, serve := commitRig(t, 0, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	awaitThen(t, runner, "the commit's push", func() bool { return wipSteps(t, objects, "t2", "wip_pushed") == 1 }, nil)

	res, err := runSession(t, nil, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, nil,
		checkpointLine(agentHead(1))+gateLogs+overBoundLine(true, "no changes to push; "+ErrPushOverBound.Error()+": the branch's diff against its merge base is 1 line over the card's 0-line bound", 1, 0))
	if err != nil {
		t.Fatal(err)
	}
	tip := forkTip(serve)
	if want := overBoundNote + " factory/t2 at " + tip; tip == serve.base || res.Commit != tip || len(res.Findings) == 0 || res.Findings[0] != want {
		t.Fatalf("result = %+v, branch at %s; want the landed push named as the work", res, tip)
	}
}

// An interim push of the tree the branch already holds pushes nothing and
// records nothing: the branch keeps its head.
func TestAnInterimPushOfTheTreeTheBranchHoldsPushesNothing(t *testing.T) {
	same := func(dir string) { os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644) }
	runner, objects, serve := wipRig(t, nil, same, same)
	runner.kube.(*fakeKube).pods["ns/pod"] = &fakePod{ns: "ns", name: "pod", phase: "Running"}
	spec := sessionSpec{id: "s-1", startRef: serve.base, repo: Repo{Owner: "sf", Name: "repo"}, messageToken: "tok", landed: &wipTip{}}

	first := runner.interimPush(context.Background(), supervisedTask("t2"), spec, "ns", "pod", nil)
	// a commit built a second later is another commit of the same tree
	for at := time.Now().Unix(); time.Now().Unix() == at; time.Sleep(10 * time.Millisecond) {
	}
	again := runner.interimPush(context.Background(), supervisedTask("t2"), spec, "ns", "pod", nil)
	if first.head == "" || again.head != first.head || len(again.parts.list) != 1 {
		t.Fatalf("outcomes = %+v, %+v; want the second to answer the first's head and its files", first, again)
	}
	if tip := forkTip(serve); tip != first.head {
		t.Fatalf("task branch = %s, want the first push's %s", tip, first.head)
	}
	if n := wipSteps(t, objects, "t2", "wip_pushed"); n != 1 {
		t.Fatalf("wip_pushed = %d, want the first push's alone", n)
	}
}

// A commit's push whose lease the end push took records nothing: the end
// push holds the work. Any other push that finds the branch moved records
// the failure.
func TestACommitsPushTheEndPushLeasedRecordsNothing(t *testing.T) {
	for _, endPushed := range []bool{false, true} {
		t.Run(fmt.Sprint("end-pushed=", endPushed), func(t *testing.T) {
			runner, objects, serve := wipRig(t, nil, func(dir string) {
				os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
			})
			runner.kube.(*fakeKube).pods["ns/pod"] = &fakePod{ns: "ns", name: "pod", phase: "Running"}
			spec := sessionSpec{id: "s-1", startRef: serve.base, repo: Repo{Owner: "sf", Name: "repo"}, messageToken: "tok", landed: &wipTip{}}
			commit, bundle, _ := runner.askWip(context.Background(), supervisedTask("t2"), spec, "ns", "pod", nil, true)
			if bundle == "" {
				t.Fatal("the pod shipped no bundle")
			}
			defer os.Remove(bundle)
			os.WriteFile(filepath.Join(serve.seed, "e.txt"), []byte("end\n"), 0o644)
			end := wipCommit(t, serve.seed, "the end push's commit")
			wipRun(t, "-C", serve.seed, "push", "-q", "-f", serve.fork, end+":refs/heads/factory/t2")

			out := runner.landWip(context.Background(), supervisedTask("t2"), spec, commit, bundle, func() bool { return endPushed })
			if out.head != "" || !strings.Contains(out.unpushed, "the task branch moved") || forkTip(serve) != end {
				t.Fatalf("outcome = %+v, branch at %s; want no push over the end push's %s", out, forkTip(serve), end)
			}
			if n, want := wipSteps(t, objects, "t2", "wip_push_failed"), map[bool]int{false: 1}[endPushed]; n != want {
				t.Fatalf("wip_push_failed = %d, want %d", n, want)
			}
		})
	}
}

// A factoryd restart reattaches to a session whose branch another history
// took (a head that does not descend from the pod's start): the start stays
// the pod's, so a session that finished with nothing new does not claim
// that head as its pushed work.
func TestARestartOnAForeignHeadKeepsThePodsStart(t *testing.T) {
	runner, objects, serve := commitRig(t, time.Hour, nil)
	session, _ := restartRig(t, runner, objects, serve, false, resultLine(true, "no changes to push"))
	foreign := wipRun(t, "-C", serve.seed, "-c", "user.name=t", "-c", "user.email=t@t", "commit-tree", "-m", "another history", wipRun(t, "-C", serve.seed, "rev-parse", "HEAD^{tree}"))
	wipRun(t, "-C", serve.seed, "push", "-q", "-f", serve.fork, foreign+":refs/heads/factory/t2")
	serve.hub.mu.Lock()
	serve.hub.branches = map[string]string{"factory/t2": foreign}
	serve.hub.mu.Unlock()
	close(runner.kube.(*fakeKube).gate)

	res, err := reattach(t, runner, session)
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome == OutcomePushed || res.Commit == foreign {
		t.Fatalf("result = %+v, want no push: %s is no push of this session", res, foreign)
	}
}

// A commit's ask under way when factoryd stops is cut, or its answer drops
// its work: the session returns, and nothing of it lands after.
func TestACommitsAskAnsweredAfterTheStopLandsNothing(t *testing.T) {
	runner, objects, serve := commitRig(t, 0, nil, func(dir string) {
		os.WriteFile(filepath.Join(dir, "b.txt"), []byte("one\n"), 0o644)
	})
	stop := make(chan struct{})
	serve.hold = func(int) int {
		close(stop)
		eventually(t, "the session's detach", func() bool {
			return strings.Contains(string(objGet(objects, "sessions/t2/timeline.jsonl")), `"step":"session_detached"`)
		})
		return 0
	}
	close(runner.kube.(*fakeKube).gate)

	_, err := runSessionIn(t, runner, SessionInput{TaskID: "t2", Attempt: 1, Model: "m"}, []string{checkpointLine(agentHead(1)) + hangLogs}, func(env *testsuite.TestActivityEnvironment) {
		env.SetWorkerStopChannel(stop)
	})
	if err == nil || !strings.Contains(err.Error(), "factoryd stopping") {
		t.Fatalf("err = %v, want the detach", err)
	}
	if n, tip := wipSteps(t, objects, "t2", "wip_pushed"), forkTip(serve); n != 0 || tip != serve.base {
		t.Fatalf("wip_pushed = %d, branch at %s; want nothing landed after the stop", n, tip)
	}
}

// codePins are the pins of the code repository's factory/update.yaml.
var codePins = []string{"upstream-images.txt", "upstream-files.txt", "Dockerfile", "Dockerfile.runner", "Dockerfile.sandbox"}

// An adapt card's push may change code, a test and a build script, and
// changes no pin file: the refusal names the file and the action. Another
// card's pin files are none, so the same change passes for it.
func TestPushRuleRefusesAPinChangeOfAnAdaptCard(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, tc := range []struct {
		name   string
		source string
		change map[string]string
		want   []string // empty: the rule passes
	}{
		{"code and a test", SourceAdapt, map[string]string{"main.go": "package main\n// adapted\n", "main_test.go": "package main\n"}, nil},
		{"a build script", SourceAdapt, map[string]string{"scripts/build.sh": "exit 0\n"}, nil},
		{"the images list", SourceAdapt, map[string]string{"upstream-images.txt": "docker.io/library/golang:1.25\n"},
			[]string{"changes the pin file upstream-images.txt", "Restore upstream-images.txt to the start's content", "change the code, the tests or the build scripts"}},
		{"a Dockerfile beside code", SourceAdapt, map[string]string{"Dockerfile.sandbox": "FROM golang:1.25\n", "main.go": "package main\n"},
			[]string{"changes the pin file Dockerfile.sandbox"}},
		{"the images list of a card that adapts nothing", SourceWebhook, map[string]string{"upstream-images.txt": "docker.io/library/golang:1.25\n"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			wipRun(t, "init", "-q", "-b", "main", dir)
			for _, f := range []string{"upstream-images.txt", "Dockerfile.sandbox"} {
				os.WriteFile(filepath.Join(dir, f), []byte("docker.io/library/golang:1.26\n"), 0o644)
			}
			base := wipCommit(t, dir, "base")
			for name, content := range tc.change {
				os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755)
				os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644)
			}
			head := wipCommit(t, dir, "head")
			var pins []string
			if tc.source == SourceAdapt {
				pins = codePins
			}
			err := RefusePinChange(wipGit{}, pins, dir, base, "", head)
			if len(tc.want) == 0 {
				if err != nil {
					t.Fatalf("RefusePinChange = %v, want the rule to pass", err)
				}
				return
			}
			if !errors.Is(err, ErrPushRefused) {
				t.Fatalf("RefusePinChange = %v, want ErrPushRefused", err)
			}
			for _, w := range tc.want {
				if !strings.Contains(err.Error(), w) {
					t.Fatalf("refusal %q does not carry %q", err, w)
				}
			}
		})
	}
}

// A session that pulled main carries main's own change to a pin file: a pin
// main changed since the start's main commit is left to the checks, and a pin
// main left alone still fails when the agent moved it back.
func TestPushRuleLeavesAPinMainChangedToTheChecks(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	dir := t.TempDir()
	wipRun(t, "init", "-q", "-b", "main", dir)
	write := func(files, dockerfile string) {
		os.WriteFile(filepath.Join(dir, "upstream-files.txt"), []byte(files), 0o644)
		os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o644)
	}
	write("node 1\n", "FROM go:1\n")
	fork := wipCommit(t, dir, "main")
	write("node 2\n", "FROM go:1\n") // the move on the card's branch
	start := wipCommit(t, dir, "move")
	wipRun(t, "-C", dir, "checkout", "-q", "-b", "side", fork)
	write("node 1\n", "FROM go:2\n") // main moved the Dockerfile meanwhile
	tip := wipCommit(t, dir, "main moved")
	wipRun(t, "-C", dir, "checkout", "-q", "main")
	pinFiles := []string{"upstream-files.txt", "Dockerfile"}

	write("node 2\n", "FROM go:2\n")
	merged := wipCommit(t, dir, "merge")
	if err := RefusePinChange(wipGit{}, pinFiles, dir, start, tip, merged); err != nil {
		t.Fatalf("RefusePinChange on a merge of main = %v, want the rule to pass", err)
	}
	if err := RefusePinChange(wipGit{}, pinFiles, dir, start, "", merged); err == nil || !strings.Contains(err.Error(), "changes the pin file Dockerfile") {
		t.Fatalf("RefusePinChange with no pulled main = %v, want the refusal naming Dockerfile", err)
	}
	write("node 1\n", "FROM go:2\n")
	back := wipCommit(t, dir, "move back")
	if err := RefusePinChange(wipGit{}, pinFiles, dir, start, tip, back); err == nil || !strings.Contains(err.Error(), "changes the pin file upstream-files.txt. The pin files") {
		t.Fatalf("RefusePinChange on a pin moved back = %v, want the refusal naming upstream-files.txt alone", err)
	}
}
