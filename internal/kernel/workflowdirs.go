package kernel

import (
	"slices"
	"strings"
)

// WorkflowDirs are the top-level directories whose contents run as
// workflows on push; an agent branch must never change any of them.
// The worker refuses the push, OpenPullRequest re-checks.
var WorkflowDirs = []string{".forgejo", ".gitea", ".github"}

// RuleProgram is the directory of the structure rules' program below
// .forgejo. No workflow runs from it, so it is no workflow path: the
// policy's class architecture decides which card changes it.
const RuleProgram = ".forgejo/layers"

// WorkflowDir is the workflow directory name names in any case, and
// whether it names one: .FORGEJO is .forgejo to every guard, so a case
// variant beside the directory, or a rename into one, is a change to it.
func WorkflowDir(name string) (string, bool) {
	dir := strings.ToLower(name)
	return dir, slices.Contains(WorkflowDirs, dir)
}

// WorkflowPath is the workflow directory that p, a slash-separated path
// from the repository's root, sits under, and whether it sits under one.
// RuleProgram and what it holds sit under none.
func WorkflowPath(p string) (string, bool) {
	if p == RuleProgram || strings.HasPrefix(p, RuleProgram+"/") {
		return "", false
	}
	top, _, _ := strings.Cut(p, "/")
	if dir, ok := WorkflowDir(top); ok {
		return dir, true
	}
	return "", false
}

// HoldsRuleProgram tells whether the top-level entry name of the type
// typ is the tree that holds RuleProgram.
func HoldsRuleProgram(name, typ string) bool {
	return typ == "tree" && strings.HasPrefix(RuleProgram, name+"/")
}

// IsRuleProgram tells whether the entry name of the type typ in the
// top-level directory dir is RuleProgram: a tree, by its exact name.
func IsRuleProgram(dir, name, typ string) bool {
	return typ == "tree" && dir+"/"+name == RuleProgram
}
