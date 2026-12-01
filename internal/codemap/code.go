package codemap

import (
	"bytes"
	"fmt"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"
)

const compactNote = "\nCompact form: comments and blank lines are out, and a guard is on one line. Read the range before an edit."

// guard is an if folded onto one line, from its first line to last.
type guard struct {
	last int
	text string
}

// fold is the guard of the if whose block holds the one statement st, when
// the joined line holds at most 120 bytes without its indentation.
func fold(src []byte, st *ts.Node) (first int, g guard, ok bool) {
	n := st.Parent()
	for n != nil && n.Kind() != "if_statement" {
		n = n.Parent()
	}
	if n == nil {
		return 0, g, false
	}
	block := n.ChildByFieldName("consequence")
	head, closing := block.PrevSibling(), ""
	for head != nil && head.IsExtra() {
		head = head.PrevSibling()
	}
	if open := block.Child(0); open != nil && open.Kind() == "{" {
		head, closing = open, " }"
	}
	row := n.StartPosition().Row
	rest, _, _ := bytes.Cut(src[n.EndByte():], []byte("\n"))
	if head == nil || head.EndPosition().Row != row || st.StartPosition().Row == row ||
		st.EndPosition().Row != st.StartPosition().Row || len(bytes.TrimSpace(rest)) > 0 {
		return 0, g, false
	}
	start := bytes.LastIndexByte(src[:n.StartByte()], '\n') + 1
	text := string(src[start:head.EndByte()]) + " " + st.Utf8Text(src) + closing
	if len(strings.TrimLeft(text, " \t")) > 120 {
		return 0, g, false
	}
	return int(row) + 1, guard{lastLine(n), text}, true
}

// codeLines is f's source by line with its comments cut and the white
// space at each line's end trimmed. A line with nothing left is "".
func (f *file) codeLines() []string {
	var b []byte
	at := uint(0)
	for _, c := range f.comments {
		if c[0] < at {
			continue
		}
		b = append(b, f.src[at:c[0]]...)
		b = append(b, bytes.Repeat([]byte("\n"), bytes.Count(f.src[c[0]:c[1]], []byte("\n")))...)
		at = c[1]
	}
	b = append(b, f.src[at:]...)
	ls := strings.Split(string(b), "\n")
	for i, l := range ls {
		ls[i] = strings.TrimRight(l, " \t\r")
	}
	return ls
}

// chunk is the lines first to last of a code page, ending with decl, the
// i-th declaration of its file.
type chunk struct {
	i           int
	decl        *Decl
	first, last int
}

// code prints head and the chunks in compact form, as many as fit in
// Limit. A first chunk too large for the page is cut at a line.
func (f *file) code(p, head string, chunks []chunk) string {
	type line struct {
		at   int
		text string
	}
	ls := f.codeLines()
	next := func(i int) string { return fmt.Sprintf("\nNext: outline path %q, from %d.", p, i) }
	var b strings.Builder
	b.WriteString(head)
	for k, c := range chunks {
		var lines []line
		size := 0
		for l := c.first; l <= c.last; l++ {
			at, s := l, ""
			if g, ok := f.guards[l]; ok && g.last <= c.last {
				s, l = fmt.Sprintf("\n%d-%d\t%s", l, g.last, g.text), g.last
			} else if l <= len(ls) && ls[l-1] != "" {
				s = fmt.Sprintf("\n%d\t%s", l, ls[l-1])
			} else {
				continue
			}
			lines = append(lines, line{at, s})
			size += len(s)
		}
		more := ""
		if k < len(chunks)-1 {
			more = next(chunks[k+1].i)
		}
		if b.Len()+size+len(compactNote)+len(more) <= Limit {
			for _, l := range lines {
				b.WriteString(l.text)
			}
			continue
		}
		if k > 0 {
			return b.String() + compactNote + next(c.i)
		}
		cutAt := func(l int) string {
			return fmt.Sprintf("\nCut at line %d of %s:%d-%d. read it with offset %d.", l, p, c.decl.First, c.decl.Last, l)
		}
		room := Limit - len(compactNote) - len(cutAt(c.last)) - len(more)
		for _, l := range lines {
			if b.Len()+len(l.text) > room {
				return b.String() + compactNote + cutAt(l.at) + more
			}
			b.WriteString(l.text)
		}
	}
	return b.String() + compactNote
}

// codeOutline prints the compact form of f's declarations from the from-th
// on, each with the lines before it, and the last with the file's end.
func (f *file) codeOutline(p, head string, from int) (string, error) {
	if from > 1 && from > len(f.decls) {
		return "", pastLast(len(f.decls), from)
	}
	end, covered := 0, 0
	for i, d := range f.decls {
		end = max(end, d.Last)
		if i < from-1 {
			covered = end
		}
	}
	var chunks []chunk
	for i := from; i <= len(f.decls); i++ {
		d := f.decls[i-1]
		if d.Last <= covered {
			continue
		}
		last := d.Last
		if last == end {
			last = max(last, f.lines)
		}
		chunks = append(chunks, chunk{i, d, covered + 1, last})
		covered = last
	}
	if len(chunks) == 0 {
		return head, nil
	}
	return f.code(p, head, chunks), nil
}
