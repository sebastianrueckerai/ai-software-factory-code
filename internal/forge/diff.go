package forge

import (
	"cmp"
	"strconv"
	"strings"
)

// FileDiff is one file's part of a unified git diff, its header and every
// hunk byte for byte. Path is the new path (a deleted file's old one);
// OldPath is the old path of a rename or copy. Added and Removed count the
// hunks' + and - lines. Piece and Pieces are 0 for a whole file; else the
// file is piece Piece of Pieces (1-based) and the counts are the piece's own.
type FileDiff struct {
	Path, OldPath  string
	Text           string
	Added, Removed int
	Piece, Pieces  int
}

// splitDiff cuts diff at its "diff --git" lines; text before the first one
// is a file without a path.
func splitDiff(diff string) []FileDiff {
	var files []FileDiff
	for rest := diff; rest != ""; {
		end := len(rest)
		if i := strings.Index(rest[1:], "\ndiff --git "); i >= 0 {
			end = i + 2
		}
		files = append(files, ParseFileDiff(rest[:end]))
		rest = rest[end:]
	}
	return files
}

func ParseFileDiff(text string) FileDiff {
	f := FileDiff{Text: text}
	var oldPath, newPath string
	inHunk := false
	for _, l := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(l, "@@ "):
			inHunk = true
		case inHunk && strings.HasPrefix(l, "+"):
			f.Added++
		case inHunk && strings.HasPrefix(l, "-"):
			f.Removed++
		case inHunk:
		case strings.HasPrefix(l, "diff --git "):
			oldPath, newPath = gitHeaderPaths(strings.TrimPrefix(l, "diff --git "))
		case strings.HasPrefix(l, "rename from "), strings.HasPrefix(l, "copy from "):
			_, oldPath, _ = strings.Cut(l, " from ")
			oldPath = unquoteGit(oldPath)
		case strings.HasPrefix(l, "rename to "), strings.HasPrefix(l, "copy to "):
			_, newPath, _ = strings.Cut(l, " to ")
			newPath = unquoteGit(newPath)
		case l == "--- /dev/null":
			oldPath = ""
		case strings.HasPrefix(l, "--- a/"), strings.HasPrefix(l, `--- "a/`):
			oldPath = strings.TrimPrefix(unquoteGit(strings.TrimSuffix(strings.TrimPrefix(l, "--- "), "\t")), "a/")
		case l == "+++ /dev/null":
			newPath = ""
		case strings.HasPrefix(l, "+++ b/"), strings.HasPrefix(l, `+++ "b/`):
			newPath = strings.TrimPrefix(unquoteGit(strings.TrimSuffix(strings.TrimPrefix(l, "+++ "), "\t")), "b/")
		}
	}
	f.Path = cmp.Or(newPath, oldPath)
	if oldPath != f.Path {
		f.OldPath = oldPath
	}
	return f
}

// gitHeaderPaths are the old and new path of a "diff --git" line's
// remainder. Of an unquoted header whose paths differ the first " b/" cut
// is a guess that a rename line corrects; one whose two paths are equal
// is found exactly, even where the path holds " b/".
func gitHeaderPaths(rest string) (oldPath, newPath string) {
	if strings.HasPrefix(rest, `"`) {
		end := 1
		for end < len(rest) && rest[end] != '"' {
			if rest[end] == '\\' {
				end++
			}
			end++
		}
		if end >= len(rest) {
			return "", ""
		}
		oldPath = strings.TrimPrefix(unquoteGit(rest[:end+1]), "a/")
		return oldPath, strings.TrimPrefix(unquoteGit(strings.TrimPrefix(rest[end+1:], " ")), "b/")
	}
	if strings.HasPrefix(rest, "a/") {
		for i := 0; i < len(rest); i++ {
			if strings.HasPrefix(rest[i:], " b/") && rest[2:i] == rest[i+3:] {
				return rest[2:i], rest[i+3:]
			}
		}
	}
	if a, b, ok := strings.Cut(rest, ` "b/`); ok {
		return strings.TrimPrefix(a, "a/"), strings.TrimPrefix(unquoteGit(`"b/`+b), "b/")
	}
	a, b, _ := strings.Cut(rest, " b/")
	return strings.TrimPrefix(a, "a/"), b
}

// unquoteGit is s with git's C-style quoting undone: git quotes a path
// that holds a quote, a backslash, a control character or, by default, a
// byte above 0x7f. An unquoted s is returned as it is.
func unquoteGit(s string) string {
	if !strings.HasPrefix(s, `"`) {
		return s
	}
	if u, err := strconv.Unquote(s); err == nil {
		return u
	}
	return s
}
