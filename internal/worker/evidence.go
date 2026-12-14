package worker

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// ChangedPathsAt are the paths that differ between the merge base of
// base and head and head, a rename under both its names.
func ChangedPathsAt(ctx context.Context, git GitEvidence, base, head string) ([]string, error) {
	out, _, err := git(ctx, "diff", "--name-only", "--no-renames", base+"..."+head)
	if err != nil {
		return nil, fmt.Errorf("git diff %s...%s: %w", base, head, err)
	}
	var paths []string
	for _, p := range strings.Split(strings.TrimSpace(out), "\n") {
		if p = strings.TrimSpace(p); p != "" {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

// EvidenceRef is a ref of a clone as the reads of a verdict's file
// evidence name it: head or main, with its commit.
type EvidenceRef struct {
	Name, Sha string
}

func (r EvidenceRef) at() string { return r.Name + " " + r.Sha[:min(len(r.Sha), 7)] }

// GitEvidence runs git in one clone for the reads of a verdict's file
// evidence: the output, cut at the runner's cap, the exit status (1 of
// grep and ls-tree is no match), and the error of a run that failed
// otherwise.
type GitEvidence func(ctx context.Context, args ...string) (out string, exit int, err error)

// EvidenceFileCap bounds the file a verdict's line is read from, in
// bytes: the worker reads the pod's clone by the same rule.
const EvidenceFileCap = 1 << 20

// EvidenceLineAt is line n of the file at path at ref, as grep prints a
// line under the ref's commit. A path the ref lacks, a file past
// EvidenceFileCap and a line past the file's end are refused, and the
// line comes back cut at checkinOutputCap.
func EvidenceLineAt(ctx context.Context, git GitEvidence, p string, n int, ref EvidenceRef) (string, bool, error) {
	object := ref.Sha + ":" + p
	kind, _, err := git(ctx, "cat-file", "-t", object)
	if err != nil || strings.TrimSpace(kind) != "blob" {
		return "", false, fmt.Errorf("%s is no file at %s", p, ref.at())
	}
	size, _, err := git(ctx, "cat-file", "-s", object)
	if err != nil {
		return "", false, fmt.Errorf("read the size of %s at %s: %w", p, ref.at(), err)
	}
	if bytes, err := strconv.Atoi(strings.TrimSpace(size)); err != nil {
		return "", false, fmt.Errorf("read the size of %s at %s: %q is no size", p, ref.at(), size)
	} else if bytes > EvidenceFileCap {
		return "", false, fmt.Errorf("%s is %d bytes at %s, more than the %d bytes a cited line's file may hold: cite a line of a smaller file", p, bytes, ref.at(), EvidenceFileCap)
	}
	blob, _, err := git(ctx, "cat-file", "-p", object)
	if err != nil {
		return "", false, fmt.Errorf("read %s at %s: %w", p, ref.at(), err)
	}
	if !utf8.ValidString(blob) || strings.ContainsRune(blob, 0) {
		return "", false, fmt.Errorf("%s is a binary file at %s: cite a line of a text file", p, ref.at())
	}
	lines := strings.Split(strings.TrimSuffix(blob, "\n"), "\n")
	if n > len(lines) {
		return "", false, fmt.Errorf("%s has %d lines at %s, not %d", p, len(lines), ref.at(), n)
	}
	line, cut := CutToolOutput(lines[n-1])
	return fmt.Sprintf("%s:%d at %s: %s", p, n, ref.at(), line), cut, nil
}

// EvidenceAbsentAt is path absent at ref. A path the ref holds is
// refused, with what the ref holds there.
func EvidenceAbsentAt(ctx context.Context, git GitEvidence, p string, ref EvidenceRef) (string, error) {
	out, _, err := git(ctx, "ls-tree", ref.Sha, "--", ":(literal)"+p)
	if err != nil {
		return "", fmt.Errorf("read the tree at %s: %w", ref.at(), err)
	}
	if entry := strings.TrimSpace(strings.SplitN(out, "\n", 2)[0]); entry != "" {
		hold := "a file"
		if strings.HasPrefix(entry, "040000") || strings.Contains(entry, " tree ") {
			hold = "a directory"
		}
		return "", fmt.Errorf("%s is at %s: %s", p, ref.at(), hold)
	}
	return fmt.Sprintf("%s is absent at %s", p, ref.at()), nil
}

// EvidenceTextAbsentAt is text in no file at ref, as the grep tool
// searches: a fixed string as a whole word, in the file at path or in
// every file with no path. A line that holds it is refused, naming the
// first file's first line.
func EvidenceTextAbsentAt(ctx context.Context, git GitEvidence, p, text string, ref EvidenceRef) (string, error) {
	files := []string{"grep", "-l", "-w", "-F", "-I", "--no-color", "-e", text, ref.Sha, "--"}
	if p != "" {
		files = append(files, ":(literal)"+p)
	}
	out, exit, err := git(ctx, files...)
	if err != nil && exit != 1 {
		return "", fmt.Errorf("grep the tree at %s: %w", ref.at(), err)
	}
	if exit == 1 {
		where := "the tree"
		if p != "" {
			where = p
		}
		return fmt.Sprintf("no line of %s at %s holds %q as a whole word", where, ref.at(), text), nil
	}
	file := strings.TrimSpace(strings.SplitN(out, "\n", 2)[0])
	if p != "" {
		return "", fmt.Errorf("a line of %s at %s holds %q", p, ref.at(), text)
	}
	// "<sha>:<path>" names the file; its first line names where the text is
	_, file, _ = strings.Cut(file, ":")
	hit, _, err := git(ctx, "grep", "-n", "-w", "-F", "-I", "--no-color", "-e", text, ref.Sha, "--", ":(literal)"+file)
	if err != nil {
		return "", fmt.Errorf("a line of %s at %s holds %q", file, ref.at(), text)
	}
	hit = strings.SplitN(strings.TrimPrefix(hit, ref.Sha+":"), "\n", 2)[0]
	return "", fmt.Errorf("a line at %s holds %q: %s", ref.at(), text, textutil.Truncate(strings.TrimSpace(hit), 300))
}
