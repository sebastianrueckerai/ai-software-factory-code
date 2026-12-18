// Package codehealth holds the code-health data: the file changes of a
// repository's main branch and the numbers a measure run reports.
package codehealth

import (
	"bytes"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Change is one file's change in one commit.
type Change struct {
	Commit       string
	CommittedAt  time.Time
	Path         string
	PreviousPath string
	Added        int
	Deleted      int
}

// ParseNumstat reads the output of
//
//	git log --first-parent -m -M -z --numstat --format='format:%x00commit %H %cI'
//
// A binary file counts 0 added and 0 deleted; a commit without a file gives
// no row. A path that is not UTF-8 is refused.
func ParseNumstat(r io.Reader) ([]Change, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	var (
		out    []Change
		commit string
		at     time.Time
		off    int
	)
	fail := func(at int, format string, a ...any) ([]Change, error) {
		return nil, fmt.Errorf("numstat at byte %d: %s", at, fmt.Sprintf(format, a...))
	}
	next := func() (string, int, bool) {
		if off > len(data) {
			return "", 0, false
		}
		start := off
		end := bytes.IndexByte(data[start:], 0)
		if end < 0 {
			end = len(data) - start
		}
		off = start + end + 1
		return string(data[start : start+end]), start, true
	}
	for {
		tok, start, ok := next()
		if !ok {
			return out, nil
		}
		if tok == "" {
			continue
		}
		if rest, isHead := strings.CutPrefix(tok, "commit "); isHead {
			head, stat, _ := strings.Cut(rest, "\n")
			f := strings.Fields(head)
			if len(f) != 2 {
				return fail(start, "commit header %q is not \"commit <hash> <date>\"", tok)
			}
			t, err := time.Parse(time.RFC3339, f[1])
			if err != nil {
				return fail(start, "commit date: %v", err)
			}
			if t.IsZero() {
				return fail(start, "commit date %s is no date of a commit", f[1])
			}
			commit, at = f[0], t
			if stat == "" {
				continue
			}
			tok, start = stat, start+len("commit ")+len(head)+1
		}
		if commit == "" {
			return fail(start, "file record %q before any commit header", tok)
		}
		parts := strings.SplitN(tok, "\t", 3)
		if len(parts) != 3 {
			return fail(start, "file record %q is not \"added<TAB>deleted<TAB>path\"", tok)
		}
		c := Change{Commit: commit, CommittedAt: at, Path: parts[2]}
		if parts[0] != "-" || parts[1] != "-" {
			var e1, e2 error
			c.Added, e1 = strconv.Atoi(parts[0])
			c.Deleted, e2 = strconv.Atoi(parts[1])
			if e1 != nil || e2 != nil || c.Added < 0 || c.Deleted < 0 {
				return fail(start, "counts %q and %q are not numbers", parts[0], parts[1])
			}
		}
		if c.Path == "" {
			old, _, ok1 := next()
			path, _, ok2 := next()
			if !ok1 || !ok2 || old == "" || path == "" {
				return fail(start, "rename record has no old and new path")
			}
			c.PreviousPath, c.Path = old, path
		}
		for _, p := range []string{c.PreviousPath, c.Path} {
			if !utf8.ValidString(p) {
				return fail(start, "path %q is not UTF-8", p)
			}
		}
		out = append(out, c)
	}
}
