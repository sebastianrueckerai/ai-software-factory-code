package kernel

import (
	"slices"
	"strings"
)

// WorkflowDirs are the top-level directories whose contents run as
// workflows on push; an agent branch must never change any of them.
// The worker refuses the push, OpenPullRequest re-checks.
var WorkflowDirs = []string{".forgejo", ".gitea", ".github"}

// WorkflowDir is the workflow directory name names in any case, and
// whether it names one: .FORGEJO is .forgejo to every guard, so a case
// variant beside the directory, or a rename into one, is a change to it.
func WorkflowDir(name string) (string, bool) {
	dir := strings.ToLower(name)
	return dir, slices.Contains(WorkflowDirs, dir)
}
