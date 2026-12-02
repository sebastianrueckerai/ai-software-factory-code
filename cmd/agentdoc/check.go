package main

import (
	"bytes"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
)

// The pins every regeneration moves: the code SHA, the policy hash, and a
// permalink's line, which any edit above the symbol shifts. A committed
// permalink still points at the code it was read from, so these alone
// never make the map stale.
var (
	shaPin    = regexp.MustCompile("((?:[Cc]ode(?: SHA)?) `)[0-9a-f]{40}`")
	policyPin = regexp.MustCompile("(policy `)[0-9a-f]{12}`")
	permaLine = regexp.MustCompile(`/blob/[0-9a-f]{40}/([^)#\s]+)#L\d+\) · ([^\s:]+):\d+`)
)

// normalize masks the pins of a map file, so two regenerations at
// different commits compare equal when the context they show is.
func normalize(b []byte) []byte {
	b = shaPin.ReplaceAll(b, []byte("${1}<sha>`"))
	b = policyPin.ReplaceAll(b, []byte("${1}<policy>`"))
	return permaLine.ReplaceAll(b, []byte("/blob/<sha>/${1}#L) · ${2}:"))
}

// stale compares the committed map under out and the committed flow file
// with a regeneration's, the pins masked, and names each file that is
// new, gone or changed, the map's in path order and the flow last. An
// empty flow skips the flow.
func stale(out, freshOut, flow, freshFlow string) ([]string, error) {
	committed, err := mapFiles(out)
	if err != nil {
		return nil, err
	}
	fresh, err := mapFiles(freshOut)
	if err != nil {
		return nil, err
	}
	all := maps.Clone(committed)
	maps.Copy(all, fresh)
	var moved []string
	for _, rel := range slices.Sorted(maps.Keys(all)) {
		switch {
		case !fresh[rel]:
			moved = append(moved, filepath.Join(out, rel)+": gone")
		case !committed[rel]:
			moved = append(moved, filepath.Join(out, rel)+": new")
		default:
			same, err := sameFile(filepath.Join(out, rel), filepath.Join(freshOut, rel))
			if err != nil {
				return nil, err
			}
			if !same {
				moved = append(moved, filepath.Join(out, rel)+": changed")
			}
		}
	}
	if flow != "" {
		same, err := sameFile(flow, freshFlow)
		if err != nil {
			return nil, err
		}
		if !same {
			moved = append(moved, flow+": changed")
		}
	}
	return moved, nil
}

// regenerated is what a regeneration under freshOut and freshFlow writes
// that differs byte for byte, pins too, from the committed map under out
// and the committed flow file, by its committed path, and the map's files
// it drops. An empty flow skips the flow.
func regenerated(out, freshOut, flow, freshFlow string) (agentdoc.Result, error) {
	res := agentdoc.Result{Files: map[string]string{}}
	committed, err := mapFiles(out)
	if err != nil {
		return res, err
	}
	fresh, err := mapFiles(freshOut)
	if err != nil {
		return res, err
	}
	pairs := map[string]string{}
	if flow != "" {
		pairs[flow] = freshFlow
	}
	for rel := range fresh {
		pairs[filepath.Join(out, rel)] = filepath.Join(freshOut, rel)
	}
	for path, freshPath := range pairs {
		b, err := os.ReadFile(freshPath) // #nosec G304 -- the check's own regeneration
		if err != nil {
			return res, err
		}
		have, err := os.ReadFile(path) // #nosec G304 -- a file of the map the caller pointed the check at
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return res, err
		}
		if err != nil || !bytes.Equal(have, b) {
			res.Files[path] = string(b)
		}
	}
	for _, rel := range slices.Sorted(maps.Keys(committed)) {
		if !fresh[rel] {
			res.Gone = append(res.Gone, filepath.Join(out, rel))
		}
	}
	return res, nil
}

// mapFiles are the map's own files under dir: its pages and raw twins.
func mapFiles(dir string) (map[string]bool, error) {
	files := map[string]bool{}
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() || (!strings.HasSuffix(path, ".md") && !strings.HasSuffix(path, ".json")) {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		files[rel] = true
		return err
	})
	return files, err
}

func sameFile(a, b string) (bool, error) {
	x, err := os.ReadFile(a) // #nosec G304 -- a file of the map the caller pointed the check at
	if err != nil {
		return false, err
	}
	y, err := os.ReadFile(b) // #nosec G304 -- the check's own regeneration
	if err != nil {
		return false, err
	}
	return bytes.Equal(normalize(x), normalize(y)), nil
}

// mirror answers where a check regenerates out and flow under scratch:
// at their own absolute paths below it, so the flow's links into the map
// resolve as they do in place, with the committed flow file copied over
// for the block to splice into.
func mirror(scratch, out, flow string) (string, string, error) {
	abs, err := filepath.Abs(out)
	if err != nil {
		return "", "", err
	}
	freshOut := filepath.Join(scratch, abs)
	if flow == "" {
		return freshOut, "", nil
	}
	if abs, err = filepath.Abs(flow); err != nil {
		return "", "", err
	}
	freshFlow := filepath.Join(scratch, abs)
	b, err := os.ReadFile(flow) // #nosec G304 -- the flow file the caller pointed the check at
	if err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(filepath.Dir(freshFlow), 0o750); err != nil {
		return "", "", err
	}
	return freshOut, freshFlow, os.WriteFile(freshFlow, b, 0o600) // #nosec G703 -- the check's own scratch copy of the flow file the caller named
}
