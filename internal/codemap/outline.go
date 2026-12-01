package codemap

import (
	"fmt"
	"io/fs"
	"path"
	"strconv"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// Outline prints the declarations of the file at p, from item from on,
// within Limit bytes. With p as "path:line" it prints the declaration
// that holds the line.
func (x *Index) Outline(p string, d Detail, from int) (string, error) {
	switch d {
	case "":
		d = Signatures
	case Names, Signatures, Docs, Code:
	default:
		return "", &Refusal{"detail is names, signatures, docs or code."}
	}
	from = max(from, 1)
	line := 0
	if i := strings.LastIndexByte(p, ':'); i >= 0 {
		if n, err := strconv.Atoi(p[i+1:]); err == nil && n > 0 {
			p, line = p[:i], n
		}
	}
	clean := path.Clean(p)
	f := x.files[clean]
	if !fs.ValidPath(clean) || f == nil {
		return "", &Refusal{x.notInTree(p, clean)}
	}
	if f.lang == nil {
		return "", &Refusal{fmt.Sprintf("outline reads %s. %s has %s: read it with offset and limit, or grep it.",
			langNames(), clean, textutil.Plural(f.lines, "line", "lines"))}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s, %s", clean, textutil.Plural(f.lines, "line", "lines"), textutil.Plural(len(f.decls), "declaration", "declarations"))
	if f.errLine > 0 {
		fmt.Fprintf(&b, ", syntax errors at line %d", f.errLine)
	}

	if line > 0 {
		var in, near *Decl
		for _, dc := range f.decls {
			if dc.First <= line && line <= dc.Last && (in == nil || dc.Last-dc.First <= in.Last-in.First) {
				in = dc
			}
			if near == nil || distance(dc, line) < distance(near, line) {
				near = dc
			}
		}
		if in == nil {
			text := fmt.Sprintf("%s:%d is in no declaration.", clean, line)
			if near != nil {
				text += fmt.Sprintf(" Nearest: %s:%d %s.", clean, near.First, near.names())
			}
			return "", &Refusal{text}
		}
		return b.String() + "\n" + in.line(d), nil
	}

	items := f.decls
	if from > 1 && from > len(items) {
		return "", &Refusal{fmt.Sprintf("%s, from %d is past the last.", textutil.Plural(len(items), "item", "items"), from)}
	}
	next := func(n int) string { return fmt.Sprintf("\nNext: outline path %q, from %d.", clean, n) }
	reserve := len(next(len(items)))
	for i := from - 1; i < len(items); i++ {
		s := "\n" + items[i].line(d)
		if b.Len()+len(s) > Limit || i < len(items)-1 && b.Len()+len(s)+reserve > Limit {
			b.WriteString(next(i + 1))
			break
		}
		b.WriteString(s)
	}
	return b.String(), nil
}

// notInTree refuses a path that is not a file of the index and names the
// paths nearest to it.
func (x *Index) notInTree(asked, clean string) string {
	dir := path.Dir(clean)
	var cands []string
	for _, p := range x.paths {
		if path.Dir(p) == dir {
			cands = append(cands, p)
		}
	}
	if len(cands) == 0 {
		cands = x.paths
	}
	best, near := -1, []string(nil)
	for _, p := range cands {
		switch dd := editDistance(clean, p); {
		case best < 0 || dd < best:
			best, near = dd, []string{p}
		case dd == best && len(near) < 3:
			near = append(near, p)
		}
	}
	text := fmt.Sprintf("no %s in the tree.", asked)
	if len(near) > 0 {
		text += " Near: " + strings.Join(near, ", ") + "."
	}
	return text
}

func editDistance(a, b string) int {
	row := make([]int, len(b)+1)
	for j := range row {
		row[j] = j
	}
	for i := 1; i <= len(a); i++ {
		prev := row[0]
		row[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			prev, row[j] = row[j], min(row[j]+1, row[j-1]+1, prev+cost)
		}
	}
	return row[len(b)]
}

func distance(d *Decl, line int) int {
	return max(d.First-line, line-d.Last, 0)
}

// names is the declaration text at detail "names".
func (d *Decl) names() string {
	switch d.Kind {
	case "func", "type":
		return d.Kind + " " + d.Name
	case "method":
		if d.Recv == "" {
			return "method " + d.Name
		}
		return "method " + d.Recv + "." + d.Name
	}
	return d.Sig
}

// line is d's line in a file outline.
func (d *Decl) line(det Detail) string {
	text := d.Sig
	if det == Names {
		text = d.names()
	}
	s := fmt.Sprintf("  %d-%d  %s", d.First, d.Last, text)
	if d.Kind != "const" && d.Kind != "var" {
		s += fmt.Sprintf("  used %d", d.Used)
	}
	if det == Docs && d.Doc != "" {
		s += "\n      " + d.Doc
	}
	return s
}
