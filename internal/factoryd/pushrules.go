package factoryd

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The push rules, one rule set for both pushes: the worker's end push
// (commitAndPush, cmd/agent-worker/main.go, whose local names alias
// these) and factoryd's interim push at a check-in, which holds all but
// the card's line bound (FitBound). SyncOnMain shapes the tree the worker
// stages for either push. WorkflowDirs (activities.go) names the
// directories the workflow-directory rule guards; each pusher brings only
// its git.

// PushGit is the git the push rules run. Git answers a token-free git
// command's stdout in dir; RunGit one under an extra environment — a
// commit identity, an index file. A failed command's error wraps its
// *exec.ExitError. The worker's end push brings its own hardened git;
// factoryd's interim push brings the scratch repo's.
type PushGit interface {
	Git(dir string, args ...string) (string, error)
	RunGit(dir string, env []string, args ...string) (string, error)
}

// ErrPushRefused is the named refusal of the rules that judge the work
// itself — the workflow-directory and migration-naming rules — so a
// caller can tell a rule's refusal, which the work can fix, from a
// failure, which the push could not be made.
var ErrPushRefused = errors.New("refusing to push")

// ErrPushOverBound is the named refusal of the card's line bound: the
// branch's diff against its merge base does not fit it, and no shape the
// pusher can give the push changes that.
var ErrPushOverBound = errors.New("push refused: over the card's line bound")

// FitBound is the card's line-bound rule on one push, and the shape the
// sync lands in. A tree that already holds main's content — the sync the
// session performed without main's ancestry — is recorded as the merge it
// is, whatever its size, so main's commits stay main's in the pull
// request's diff. A branch whose diff against its merge base is over the
// bound is merged with main by the rule when that fits; what no merge can
// fit is refused by name. identity and message make the rule's merge
// commit: the end push's attribution.
func FitBound(g PushGit, send, head, tree, base, guard, mainHead string, bound int, identity []string, message string) (string, string, error) {
	if bound <= 0 {
		return head, guard, nil
	}
	mb, err := g.Git(send, "merge-base", head, mainHead)
	if err != nil {
		return "", "", err
	}
	billed, err := ChangedLines(g, send, mb, head)
	if err != nil {
		return "", "", err
	}
	merge := func(t string) (string, string, error) {
		h, err := g.RunGit(send, identity, "commit-tree", t, "-p", base, "-p", mainHead, "-m", message)
		return h, mainHead, err
	}
	merged, mErr := mergedTree(g, send, mb, head, mainHead)
	// the faithful sync: the tree is what a merge with main would give, on
	// a branch main has moved past; one that holds main already has none
	if mErr == nil && mb != mainHead && merged == tree && fits(g, send, mainHead, tree, bound) {
		return merge(tree)
	}
	if billed <= bound {
		return head, guard, nil
	}
	if mErr == nil && fits(g, send, mainHead, merged, bound) {
		return merge(merged)
	}
	return "", "", fmt.Errorf("%w: the branch's diff against its merge base is %d lines over the card's %d-line bound. Merge main, run the checks, and push again. If the merge cannot fit, the card closes into a successor",
		ErrPushOverBound, billed-bound, bound)
}

// overBoundMeasure reads FitBound's refusal: the branch's changed lines
// over the bound, and the bound.
var overBoundMeasure = regexp.MustCompile(`is (\d+) lines over the card's (\d+)-line bound`)

// ChangedLines is the insertions plus deletions between two commits,
// trees or both; a diff git cannot run is an error, never zero lines.
func ChangedLines(g PushGit, send, a, b string) (int, error) {
	short, err := g.Git(send, "diff", "-M", "--shortstat", a, b)
	if err != nil {
		return 0, err
	}
	return shortstatLines(short), nil
}

// shortstatPart reads git diff --shortstat's counts: "3 files changed,
// 40 insertions(+), 7 deletions(-)", parts absent when zero.
var shortstatPart = regexp.MustCompile(`(\d+) (file|insertion|deletion)`)

// shortstatLines is a shortstat's insertions plus deletions.
func shortstatLines(s string) int {
	changed := 0
	for _, m := range shortstatPart.FindAllStringSubmatch(s, -1) {
		if m[2] == "file" {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		changed += n
	}
	return changed
}

// fits is whether the diff between a and b holds the bound; a diff that
// cannot run does not.
func fits(g PushGit, send, a, b string, bound int) bool {
	n, err := ChangedLines(g, send, a, b)
	return err == nil && n <= bound
}

// mergedTree is the three-way merge of head and mainHead over base as a
// tree, when git can make it without conflicts. head and mainHead may be
// trees. A path one side deletes and the other leaves alone is deleted.
func mergedTree(g PushGit, send, base, head, mainHead string) (string, error) {
	idx := filepath.Join(send, "fit-index")
	defer os.Remove(idx)
	if _, err := g.RunGit(send, []string{"GIT_INDEX_FILE=" + idx}, "read-tree", "-m", "--aggressive", base, head, mainHead); err != nil {
		return "", err
	}
	return g.RunGit(send, []string{"GIT_INDEX_FILE=" + idx}, "write-tree")
}

// MainBases are the two merge bases with main's head a push weighs, each
// with its read's error: Start, of the session's base, the main commit the
// start holds; Fork, of the agent's HEAD.
type MainBases struct {
	Start, Fork       string
	StartErr, ForkErr error
}

// ReadMainBases reads base's and agent's merge bases with mainHead.
func ReadMainBases(g PushGit, send, base, mainHead, agent string) MainBases {
	var b MainBases
	b.Start, b.StartErr = g.Git(send, "merge-base", base, mainHead)
	b.Fork, b.ForkErr = g.Git(send, "merge-base", agent, mainHead)
	return b
}

// SyncOnMain is the tree a push commits on the session's start base: tree
// itself, unless the agent's HEAD forks from main before the main commit
// the start holds (it reset behind the start's sync with main), the merge
// bases b tells. The start's ancestry holds main's commits between the two
// and tree lacks them, so a commit of tree on the start would revert them,
// unseen when the line bound fits them. Then it is the start's main
// content plus the agent's own changes since its fork, or a refusal where
// both change the same files. A HEAD with no history in common with main
// is refused: nothing tells which of its files are its own changes. The
// refusals fit the 300 bytes factoryd reads of a refused /wip answer.
func SyncOnMain(g PushGit, send string, b MainBases, base, agent, tree string) (string, error) {
	start, err := b.Start, b.StartErr
	if err != nil {
		return tree, nil
	}
	fork, err := b.Fork, b.ForkErr
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", fmt.Errorf("%w: your branch shares no history with main (your HEAD %s has no commit in common with it): run `git reset --soft %s` to put your files on the session's start, check that `git diff --cached %s` shows only your changes, and run the checks",
			ErrPushRefused, short(agent), short(base), short(base))
	}
	if err != nil || fork == start {
		return tree, nil
	}
	if _, err := g.Git(send, "merge-base", "--is-ancestor", fork, start); err != nil {
		return tree, nil
	}
	merged, err := mergedTree(g, send, fork, tree, start)
	if err != nil {
		return "", fmt.Errorf("%w: your HEAD forks from main at %s, behind main's %s that the start already holds; your files lack main's commits between the two, and your branch and main both change some of the same files: run `git merge origin/main`, resolve any conflicts and run the checks",
			ErrPushRefused, short(fork), short(start))
	}
	return merged, nil
}

// RefuseWorkflowDirChange stops a push whose tree entries for the
// workflow directories (.forgejo, .gitea, .github) differ from the
// base's: Forgejo's protected_file_patterns rejects every new factory/*
// branch outright, so branch protection cannot gate this — the pusher,
// trusted, is where the guard lives (the worker runs it with the agent
// already dead; factoryd's interim push in a repo it built itself).
// Object ids are compared, never a diff's path listing, so a rename out
// of the directory, a quoted non-ASCII name or a mode change all show.
// Computed against own, the repo the pusher itself fetched and staged,
// never the agent-controlled repo. The refusal carries the action: the
// rule lets no agent change a workflow directory, so the change is
// reverted.
func RefuseWorkflowDirChange(g PushGit, own, base, head string) error {
	was, err := workflowTreeEntries(g, own, base)
	if err != nil {
		return err
	}
	now, err := workflowTreeEntries(g, own, head)
	if err != nil {
		return err
	}
	for _, dir := range WorkflowDirs {
		if was[dir] != now[dir] {
			return fmt.Errorf("%w: %s/ differs from the base (%s): revert the workflow directory change; the rule lets no agent change it", ErrPushRefused, dir, base)
		}
	}
	return nil
}

// workflowTreeEntries maps each workflow directory to the ls-tree lines
// (mode, type, object id, name) of every top-level entry in commit naming
// it in any case (WorkflowDir); an absent directory has no key. A commit
// that does not exist fails, it never reads as "no workflow directories".
func workflowTreeEntries(g PushGit, own, commit string) (map[string]string, error) {
	out, err := g.Git(own, "ls-tree", commit)
	if err != nil {
		return nil, err
	}
	entries := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		_, name, _ := strings.Cut(line, "\t")
		if dir, ok := WorkflowDir(name); ok {
			entries[dir] += line + "\n"
		}
	}
	return entries, nil
}

// migrationName is the pattern a migration file carries: a UTC timestamp
// and a slug, never the next number (roadmap 186's guide sentence, now a
// guard).
var migrationName = regexp.MustCompile(`^[0-9]{14}_[a-z0-9_]+\.sql$`)

// RefuseMisnamedMigrations stops a push that adds a .sql file under one
// of the policy's migration directory globs — a glob with ** in it; an
// exact path like internal/policy/schema.sql marks one file for review,
// not a directory of timestamped migrations — whose name is off the
// pattern. Only added files are judged: an edited migration keeps its
// name. The listing runs with --no-renames and core.quotePath off, so a
// rename into a bad name lists as an add and a non-ASCII path prints raw
// (RefuseWorkflowDirChange's comment names the same holes). Like it a
// guard of the trusted pusher, run in the repo it built itself; the
// refusal reaches the next session as a finding.
func RefuseMisnamedMigrations(g PushGit, globs []string, own, base, head string) error {
	var dirs []string
	for _, glob := range globs {
		if strings.Contains(glob, "**") {
			dirs = append(dirs, glob)
		}
	}
	if len(dirs) == 0 {
		return nil
	}
	out, err := g.Git(own, "-c", "core.quotePath=off", "diff", "--name-only", "--diff-filter=A", "--no-renames", base, head)
	if err != nil {
		return err
	}
	for _, p := range strings.Split(out, "\n") {
		if !strings.HasSuffix(p, ".sql") || !slices.ContainsFunc(dirs, func(glob string) bool { return policy.GlobMatch(glob, p) }) {
			continue
		}
		if !migrationName.MatchString(path.Base(p)) {
			return fmt.Errorf("%w: migration %s is misnamed: <UTC yyyymmddhhmmss>_<slug>.sql, never the next number", ErrPushRefused, p)
		}
	}
	return nil
}

// testFile matches the files whose test names the rule guards: Go's and
// the front-end naming the battery saw lose tests to a write.
var testFile = regexp.MustCompile(`(_test\.go|\.test\.[a-z]+|\.spec\.[a-z]+)$`)

// goTestName matches Go's test functions; jsTestTitle matches the titles
// of it( and test( calls. Go's regexp holds no backreference, so the
// three quote forms are three alternatives; the title is the first
// non-empty group of a match.
var (
	goTestName  = regexp.MustCompile(`(?m)^func (Test|Fuzz|Benchmark|Example)[A-Za-z0-9_]+\(`)
	jsTestTitle = regexp.MustCompile(`(?m)^\s*(?:it|test)\("([^"\n]{1,200})"|^\s*(?:it|test)\('([^'\n]{1,200})'|^\s*(?:it|test)\(` + "`" + `([^` + "`" + `\n]{1,200})` + "`")
)

// testNames reads one commit's test files and the names each holds: the
// Go test functions and the front-end titles. The names keep their file
// order, so a refusal names the first lost test the file carries.
func testNames(g PushGit, own, commit string) (map[string][]string, error) {
	out, err := g.Git(own, "ls-tree", "-r", "--name-only", commit)
	if err != nil {
		return nil, err
	}
	names := map[string][]string{}
	for _, file := range strings.Split(out, "\n") {
		if !testFile.MatchString(file) {
			continue
		}
		body, err := g.Git(own, "show", commit+":"+file)
		if err != nil {
			return nil, err
		}
		var held []string
		for _, m := range goTestName.FindAllStringSubmatch(body, -1) {
			held = append(held, strings.TrimSuffix(m[0], "(")[len("func "):])
		}
		for _, m := range jsTestTitle.FindAllStringSubmatch(body, -1) {
			for _, g := range m[1:] {
				if g != "" {
					held = append(held, g)
					break
				}
			}
		}
		names[file] = held
	}
	return names, nil
}

// RefuseRemovedTests stops a push whose head lost a test the base holds:
// three small runs overwrote a test file with write and shipped without
// the tests it replaced. In each file the base and the head both hold
// that matches *_test.go, *.test.* or *.spec.*, it reads the test names
// (Go's Test, Fuzz, Benchmark and Example functions, the titles of it(
// and test() and refuses a name the head lacks; a file the head deletes
// and a test the head adds both pass. The next session reads the refusal
// as a finding. Computed against own, as the other rules are.
func RefuseRemovedTests(g PushGit, own, base, head string) error {
	baseNames, err := testNames(g, own, base)
	if err != nil {
		return err
	}
	headNames, err := testNames(g, own, head)
	if err != nil {
		return err
	}
	for file, held := range baseNames {
		if _, ok := headNames[file]; !ok {
			continue
		}
		for _, name := range held {
			if !slices.Contains(headNames[file], name) {
				return fmt.Errorf("%w: %s lost %s, which the base holds: put it back, or call escalate if the card needs it gone", ErrPushRefused, file, name)
			}
		}
	}
	return nil
}
