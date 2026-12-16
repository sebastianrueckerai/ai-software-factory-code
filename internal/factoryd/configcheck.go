package factoryd

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/prompts"
)

// CheckTree is the loader's whole judgement of a tree's files, which
// `factoryd config check` runs too: policy.ParseTree, every class a track
// names must allow every model of the ladder, else a task would be refused
// mid-run, and every project's steps must fit their profiles
// (prompts.CheckStepChange), else its sessions could not start.
func CheckTree(files map[string][]byte, ladder []string) (policy.Tree, error) {
	tree, err := policy.ParseTree(files)
	if err != nil {
		return policy.Tree{}, err
	}
	if err := errors.Join(fitsLadder(tree, ladder), fitsProfiles(tree)); err != nil {
		return policy.Tree{}, err
	}
	return tree, nil
}

// fitsProfiles holds every project's steps against the profiles, one line
// per step that does not fit, prefixed with the project's file.
func fitsProfiles(t policy.Tree) error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(t.Projects)) {
		steps := t.Projects[name].Steps
		for _, step := range slices.Sorted(maps.Keys(steps)) {
			if err := prompts.CheckStepChange(step, steps[step]); err != nil {
				errs = append(errs, policy.InFile(policy.ProjectFile(name), fmt.Errorf("steps: %w", err)))
			}
		}
	}
	return errors.Join(errs...)
}

// CheckChange judges a change of the tree the loader's way before the
// console commits it: files is the tree at infra's head, changes maps a
// path to its new content, nil deleting the file, and CheckTree judges.
func CheckChange(files, changes map[string][]byte, ladder []string) error {
	tree := maps.Clone(files)
	for path, b := range changes {
		if b == nil {
			delete(tree, path)
		} else {
			tree[path] = b
		}
	}
	_, err := CheckTree(tree, ladder)
	return err
}
