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
	if err := CheckParsedTree(tree, ladder); err != nil {
		return policy.Tree{}, err
	}
	return tree, nil
}

// CheckParsedTree is CheckTree's judgement of a tree already parsed: every
// class a track names allows every model of the ladder, and every
// project's steps fit their profiles.
func CheckParsedTree(tree policy.Tree, ladder []string) error {
	return errors.Join(fitsLadder(tree, ladder), fitsProfiles(tree))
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

// fitsLadder holds every class a track of any process names against the
// ladder, one line per class and missing model.
func fitsLadder(t policy.Tree, ladder []string) error {
	var errs []error
	seen := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(t.Processes)) {
		for _, track := range policy.TrackNames {
			tr, ok := t.Processes[name].Tracks.Track(track)
			for _, m := range ladder {
				if !ok || tr.Class == "" || seen[tr.Class+" "+m] || t.Document.AllowsModel([]string{tr.Class}, m) {
					continue
				}
				seen[tr.Class+" "+m] = true
				errs = append(errs, fmt.Errorf("%s: capability class %q does not allow the ladder model %q (track %s of %s starts it)",
					policy.FilePolicy, tr.Class, m, track, policy.ProcessFile(name)))
			}
		}
	}
	return errors.Join(errs...)
}
