package worker

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// The push rules, one rule set for both pushes: the worker's end push
// (commitAndPush, cmd/agent-worker/main.go, whose local names alias
// these) and factoryd's interim push at a check-in. SyncOnMain shapes the
// tree the worker stages for either push, and SyncMerge the end push's
// parents. WorkflowDirs (workflow_activities.go) names the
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

// MergeAction is the way on of a session whose work no longer merges into
// branch into, main or its stage's: the merge queue's send-back and the
// hand-in's refusal say it.
func MergeAction(into string) string {
	what, own := "", "the branch"
	if into != kernel.MainBranch {
		what, own = "The cards of this card's stage merge into the branch "+into+". ", "this card's own branch"
	}
	return what + fmt.Sprintf("Merge %[1]s into %[2]s with `git merge origin/%[1]s` (the clone's origin/%[1]s is %[1]s at this session's start), "+
		"resolve every conflict keeping both %[1]s's changes and this task's, run the tests of the packages you touched, and end the session. "+
		"Leave .forgejo/ as the merge brings it from %[1]s.", into, own)
}

// PushMessage is subject with the net reverts of the agent's commits since start,
// mainHead's left out: the one commit that a push makes of them says what they
// take off main (forge.NetReverts), and what they bring back. underWay is the
// commit of a revert that the agent made and never committed, "" for none.
func PushMessage(g PushGit, dir, start, agent, mainHead, underWay, subject string) (string, error) {
	out, err := g.Git(dir, "log", "--format=%H%n%B%x00", "--grep=^This reverts commit ", agent, "^"+start, "^"+mainHead)
	if err != nil {
		return "", err
	}
	reverts := map[string][]string{}
	for c := range strings.SplitSeq(out, "\x00") {
		if sha, message, ok := strings.Cut(strings.TrimSpace(c), "\n"); ok {
			reverts[sha] = forge.RevertedBy(message)
		}
	}
	if underWay != "" {
		reverts["the work tree"] = []string{underWay}
	}
	if len(reverts) == 0 {
		return subject, nil
	}
	// the agent's other commits: a revert of one is no revert of anything pushed
	own, err := g.Git(dir, "rev-list", agent, "^"+start, "^"+mainHead)
	if err != nil {
		return "", err
	}
	for _, sha := range strings.Fields(own) {
		if _, ok := reverts[sha]; !ok {
			reverts[sha] = nil
		}
	}
	return forge.RevertLines(subject, forge.NetReverts(reverts)), nil
}

// SyncMerge is the shape of one push: a tree that already holds main's
// content, the sync the session performed without main's ancestry, on a
// branch main has moved past, is recorded as the merge it is, so main's
// commits stay main's in the pull request's diff. Any other head stays.
// identity and message make the merge commit: the end push's attribution.
func SyncMerge(g PushGit, send, head, tree, base, guard, mainHead string, identity []string, message string) (string, string, error) {
	mb, err := g.Git(send, "merge-base", head, mainHead)
	if err != nil {
		return "", "", err
	}
	if mb == mainHead {
		return head, guard, nil
	}
	if merged, err := mergedTree(g, send, mb, head, mainHead); err != nil || merged != tree {
		return head, guard, nil
	}
	h, err := g.RunGit(send, identity, "commit-tree", tree, "-p", base, "-p", mainHead, "-m", message)
	return h, mainHead, err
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
	// Into is the branch the work merges into, "" for main.
	Into              string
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
// refusals fit the 400 bytes factoryd reads of a refused /wip answer.
func SyncOnMain(g PushGit, send string, b MainBases, base, agent, tree string) (string, error) {
	into := cmp.Or(b.Into, kernel.MainBranch)
	start, err := b.Start, b.StartErr
	if err != nil {
		return tree, nil
	}
	fork, err := b.Fork, b.ForkErr
	if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", fmt.Errorf("%w: your branch shares no history with %s (your HEAD %s has no commit in common with it): run `git reset --soft %s` to put your files on the session's start, check that `git diff --cached %s` shows only your changes, and run the checks",
			ErrPushRefused, into, textutil.ShortSHA(agent), textutil.ShortSHA(base), textutil.ShortSHA(base))
	}
	if err != nil || fork == start {
		return tree, nil
	}
	if _, err := g.Git(send, "merge-base", "--is-ancestor", fork, start); err != nil {
		return tree, nil
	}
	merged, err := mergedTree(g, send, fork, tree, start)
	if err != nil {
		return "", fmt.Errorf("%[1]w: your HEAD forks from %[4]s at %[2]s, behind %[4]s's %[3]s that the start already holds; your files lack %[4]s's commits between the two, and your branch and %[4]s both change some of the same files: run `git merge origin/%[4]s`, resolve any conflicts and run the checks",
			ErrPushRefused, textutil.ShortSHA(fork), textutil.ShortSHA(start), into)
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
// reverted. trunk is the commit of the other branch that the session may merge
// (MERGES_ALSO), "" for none: a directory as that commit holds it is no agent's
// change.
func RefuseWorkflowDirChange(g PushGit, own, base, trunk, head string) error {
	was, err := workflowTreeEntries(g, own, base)
	if err != nil {
		return err
	}
	now, err := workflowTreeEntries(g, own, head)
	if err != nil {
		return err
	}
	main := was
	if trunk != "" {
		if main, err = workflowTreeEntries(g, own, trunk); err != nil {
			return err
		}
	}
	for _, dir := range kernel.WorkflowDirs {
		if was[dir] != now[dir] && main[dir] != now[dir] {
			return fmt.Errorf("%w: %s/ differs from the base (%s): revert the workflow directory change; the rule lets no agent change it", ErrPushRefused, dir, base)
		}
	}
	return nil
}

// workflowTreeEntries maps each workflow directory to the ls-tree lines
// (mode, type, object id, name) of every top-level entry in commit naming
// it in any case (WorkflowDir); an absent directory has no key. The tree
// that holds the rule program gives the lines of its own entries instead,
// the program's left out (kernel.IsRuleProgram). A commit that does not
// exist fails, it never reads as "no workflow directories".
func workflowTreeEntries(g PushGit, own, commit string) (map[string]string, error) {
	out, err := g.Git(own, "ls-tree", commit)
	if err != nil {
		return nil, err
	}
	entries := map[string]string{}
	for _, line := range strings.Split(out, "\n") {
		meta, name, _ := strings.Cut(line, "\t")
		dir, ok := kernel.WorkflowDir(name)
		if !ok {
			continue
		}
		if !kernel.HoldsRuleProgram(name, treeType(meta)) {
			entries[dir] += line + "\n"
			continue
		}
		inner, err := g.Git(own, "ls-tree", commit+":"+name)
		if err != nil {
			return nil, err
		}
		for _, l := range strings.Split(inner, "\n") {
			m, n, _ := strings.Cut(l, "\t")
			if l != "" && !kernel.IsRuleProgram(name, n, treeType(m)) {
				entries[dir] += name + "/" + l + "\n"
			}
		}
	}
	return entries, nil
}

// treeType is the type of the ls-tree line whose mode, type and object id
// are meta.
func treeType(meta string) string {
	if f := strings.Fields(meta); len(f) == 3 {
		return f[1]
	}
	return ""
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
// refusal reaches the next session as a finding. trunk is as in
// RefuseWorkflowDirChange: a file that it holds is no agent's.
func RefuseMisnamedMigrations(g PushGit, globs []string, own, base, trunk, head string) error {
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
	ownFile, err := notOf(g, own, trunk, head)
	if err != nil {
		return err
	}
	for _, p := range strings.Split(out, "\n") {
		if !ownFile(p) || !strings.EqualFold(path.Ext(p), ".sql") || !slices.ContainsFunc(dirs, func(glob string) bool { return policy.GlobMatch(glob, p) }) {
			continue
		}
		if !migrationName.MatchString(path.Base(p)) {
			return fmt.Errorf("%w: migration %s is misnamed: <UTC yyyymmddhhmmss>_<slug>.sql, never the next number", ErrPushRefused, p)
		}
	}
	return nil
}

// notOf tells of a path whether head holds it other than trunk does, and true of
// each with no trunk.
func notOf(g PushGit, own, trunk, head string) (func(p string) bool, error) {
	if trunk == "" {
		return func(string) bool { return true }, nil
	}
	out, err := g.Git(own, "-c", "core.quotePath=off", "diff", "--name-only", "--no-renames", trunk, head)
	if err != nil {
		return nil, err
	}
	differ := strings.Split(out, "\n")
	return func(p string) bool { return slices.Contains(differ, p) }, nil
}

// RefusePinChange stops a push whose head holds one of pins with any other
// content than the factory wrote: the one its card's session started on,
// which holds the move, or the clean merge of that one with main's. tip is
// the main commit the agent pulled past the start, "" for none. A merge of a
// pin file with a conflict passes nothing: no session resolves it. The
// refusal says what to change instead. With no pins the rule is off.
func RefusePinChange(g PushGit, pins []string, own, start, tip, head string) error {
	fork := ""
	var changed []string
	for _, pin := range pins {
		var at [2]string
		for i, commit := range []string{start, head} {
			var err error
			if at[i], err = pinEntry(g, own, commit, pin); err != nil {
				return err
			}
		}
		if at[0] == at[1] {
			continue
		}
		if tip != "" {
			if fork == "" {
				var err error
				if fork, err = g.Git(own, "merge-base", start, tip); err != nil {
					return err
				}
			}
			merged, clean, err := mergedPin(g, own, pin, fork, start, tip)
			if err != nil {
				return err
			}
			if clean && merged == at[1] {
				continue
			}
		}
		changed = append(changed, pin)
	}
	if len(changed) > 0 {
		return fmt.Errorf("%w: your push changes the pin file %s. The pin files (%s) hold the pinned versions, and this card's branch holds the factory's move of one, so a push keeps each as the session's start has it, or as a clean merge of main writes it. Undo your own change: `git checkout %s -- %s`. Then change the code, the tests or the build scripts that fail against the new version",
			ErrPushRefused, strings.Join(changed, ", "), strings.Join(pins, ", "), textutil.ShortSHA(start), changed[0])
	}
	return nil
}

// pinEntry is file pin's entry in commit's tree, its mode and its blob, ""
// for none.
func pinEntry(g PushGit, own, commit, pin string) (string, error) {
	line, err := g.Git(own, "ls-tree", "--full-tree", commit, "--", ":(literal)"+pin)
	entry, _, _ := strings.Cut(line, "\t")
	return entry, err
}

// mergedPin is the entry of file pin after the three-way merge of start and
// tip over fork, clean false when the two conflict.
func mergedPin(g PushGit, own, pin, fork, start, tip string) (entry string, clean bool, err error) {
	var at [3]string // start's, fork's and tip's, in merge-file's order
	for i, commit := range []string{start, fork, tip} {
		if at[i], err = pinEntry(g, own, commit, pin); err != nil {
			return "", false, err
		}
	}
	switch {
	case at[0] == at[1]:
		return at[2], true, nil
	case at[2] == at[1]:
		return at[0], true, nil
	}
	files := []string{"merge-file", "-q"}
	defer func() {
		for _, f := range files[2:] {
			_ = os.Remove(filepath.Join(own, f))
		}
	}()
	for _, e := range at {
		f := strings.Fields(e)
		if len(f) != 3 || f[0] != strings.Fields(at[0] + " -")[0] {
			return "", false, nil // one side deletes the file or changes its mode
		}
		name, err := g.Git(own, "unpack-file", f[2])
		if err != nil {
			return "", false, err
		}
		files = append(files, name)
	}
	if _, err := g.Git(own, files...); err != nil {
		if exit := (*exec.ExitError)(nil); errors.As(err, &exit) && exit.ExitCode() > 0 && exit.ExitCode() < 128 {
			return "", false, nil // the count of its conflicts
		}
		return "", false, err
	}
	blob, err := g.Git(own, "hash-object", "--no-filters", files[2])
	mode, _, _ := strings.Cut(at[0], " ")
	return mode + " blob " + blob, true, err
}

// RefuseRemovingMigrations stops a push that adds, to a migration of the
// factory's schema or to the policy schema, a statement that the release
// before it cannot run beside (schema.Contractions). A file the push adds
// is judged whole, a file it edits by the statements its base lacks. A
// removal is exempt from the scan and changes no code: a push that adds
// one beside a change to a file that is no migration and no test is
// refused. The listing runs with the flags of RefuseMisnamedMigrations.
// CI runs the same scan over every file (TestEveryMigrationOnlyAdds in
// internal/schema). trunk is as in RefuseWorkflowDirChange: a file or a statement
// that it holds is no agent's.
func RefuseRemovingMigrations(g PushGit, own, base, trunk, head string) error {
	out, err := g.Git(own, "-c", "core.quotePath=off", "diff", "--name-status", "--no-renames", base, head)
	if err != nil {
		return err
	}
	ownFile, err := notOf(g, own, trunk, head)
	if err != nil {
		return err
	}
	var removal, other string
	for _, line := range strings.Split(out, "\n") {
		status, p, ok := strings.Cut(line, "\t")
		switch {
		case !ok || !ownFile(p):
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
		if trunk != "" {
			// a file that trunk lacks has none of its statements
			if text, err := g.Git(own, "show", trunk+":"+p); err == nil {
				before = append(before, schema.Contractions(text)...)
			}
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
