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

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/bump"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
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

// OverBound is FitBound's refusal over the card's line bound: the branch's
// changed lines over the bound and the bound itself, as the worker reports
// them in its result (harness.OverBound).
type OverBound struct {
	Over, Bound int
}

func (o OverBound) Error() string {
	return fmt.Sprintf("%s: the branch's diff against its merge base is %d lines over the card's %d-line bound. Merge main, run the checks, and push again. If the merge cannot fit, the card closes into a successor",
		ErrPushOverBound, o.Over, o.Bound)
}

func (o OverBound) Unwrap() error { return ErrPushOverBound }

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
	return "", "", OverBound{Over: billed - bound, Bound: bound}
}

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

// RefuseMisnamedMigrations stops a push that adds a .sql file, its
// extension in any case, under one of the policy's migration directory
// globs — a glob with ** in it; an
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
		if !strings.EqualFold(path.Ext(p), ".sql") || !slices.ContainsFunc(dirs, func(glob string) bool { return policy.GlobMatch(glob, p) }) {
			continue
		}
		if !migrationName.MatchString(path.Base(p)) {
			return fmt.Errorf("%w: migration %s is misnamed: <UTC yyyymmddhhmmss>_<slug>.sql, never the next number", ErrPushRefused, p)
		}
	}
	return nil
}

// PinFilesOf are the files a session of card t may not change: the pin
// files of an adapt card, whose branch holds the move the session adapts the
// code to, none for any other card.
func PinFilesOf(t Task) []string {
	if t.Source == SourceAdapt {
		return bump.PinFiles
	}
	return nil
}

// RefusePinChange stops a push that changes one of pins from the content
// its card's session started on, which holds the move. tip is the main
// commit the agent pulled past the start, "" for none: a pin file that main
// changed since the start's main commit is main's own change, which the
// push carries, so the rule leaves it to the checks. The refusal says what
// to change instead. With no pins the rule is off. The listing runs with the
// flags of RefuseMisnamedMigrations.
func RefusePinChange(g PushGit, pins []string, own, start, tip, head string) error {
	if len(pins) == 0 {
		return nil
	}
	list := func(a, b string) ([]string, error) {
		out, err := g.Git(own, slices.Concat([]string{"-c", "core.quotePath=off", "diff", "--name-only", "--no-renames", a, b, "--"}, pins)...)
		return strings.Fields(out), err
	}
	changed, err := list(start, head)
	if err != nil {
		return err
	}
	if tip != "" && len(changed) > 0 {
		fork, err := g.Git(own, "merge-base", start, tip)
		if err != nil {
			return err
		}
		byMain, err := list(fork, tip)
		if err != nil {
			return err
		}
		changed = slices.DeleteFunc(changed, func(f string) bool { return slices.Contains(byMain, f) })
	}
	if len(changed) > 0 {
		return fmt.Errorf("%w: this card's branch holds the move of a pin, and your push changes the pin file %s. The pin files (%s) are the factory's: a changed pin undoes the move this card adapts the code to. Restore %s to the start's content, and change the code, the tests or the build scripts that fail against the new version",
			ErrPushRefused, strings.Join(changed, ", "), strings.Join(pins, ", "), changed[0])
	}
	return nil
}

// RefuseRemovingMigrations stops a push that adds, to a migration of the
// factory's schema or to the policy schema, a statement that the release
// before it cannot run beside (schema.Contractions). A file the push adds
// is judged whole, a file it edits by the statements its base lacks. A
// removal is exempt from the scan and changes no code: a push that adds
// one beside a change to a file that is no migration and no test is
// refused. The listing runs with the flags of RefuseMisnamedMigrations.
// CI runs the same scan over every file (TestEveryMigrationOnlyAdds in
// internal/schema).
func RefuseRemovingMigrations(g PushGit, own, base, head string) error {
	out, err := g.Git(own, "-c", "core.quotePath=off", "diff", "--name-status", "--no-renames", base, head)
	if err != nil {
		return err
	}
	var removal, other string
	for _, line := range strings.Split(out, "\n") {
		status, p, ok := strings.Cut(line, "\t")
		switch {
		case !ok:
			continue
		case status == "A" && schema.IsRemoval(p):
			removal = p
		case !schema.IsMigration(p) && !strings.HasSuffix(p, "_test.go"):
			other = p
		}
		if (status != "A" && status != "M") || !schema.MustOnlyAdd(p) {
			continue
		}
		var before []schema.Contraction
		if status == "M" {
			text, err := g.Git(own, "show", base+":"+p)
			if err != nil {
				return err
			}
			before = schema.Contractions(text)
		}
		text, err := g.Git(own, "show", head+":"+p)
		if err != nil {
			return err
		}
		for _, c := range schema.Contractions(text) {
			if !slices.Contains(before, c) {
				return fmt.Errorf("%w: %s", ErrPushRefused, schema.OnlyAddsRefusal(p, c))
			}
		}
	}
	if removal != "" && other != "" {
		return fmt.Errorf("%w: migration %s is a removal, and this push also changes %s. A removal changes no code. "+
			"Push the removal with only migrations and tests beside it, and the change to %s in a push of its own.", ErrPushRefused, removal, other, other)
	}
	return nil
}
