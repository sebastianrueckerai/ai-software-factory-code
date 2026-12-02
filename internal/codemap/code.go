package codemap

import (
	"bytes"
	"cmp"
	"fmt"
	"slices"
	"strings"

	ts "github.com/tree-sitter/go-tree-sitter"
)

const compactNote = "\nCompact form: comments and blank lines are out, and a guard is on one line. Read the range before an edit."

// guard is an if folded onto one line, from its first line to last.
type guard struct {
	last int
	text string
}

// jumps are the statements a guard's block may hold.
var jumps = map[string]bool{"return_statement": true, "continue_statement": true, "break_statement": true, "throw_statement": true, "raise_statement": true}

// fold is the guard of the if n: n has no else, its block holds one
// statement besides comments, a jump on a line of its own, and its lines
// without comments join into one line of at most 120 bytes without its
// indentation: the if line, the statement and a closing brace.
func (f *file) fold(n *ts.Node) (first int, g guard, ok bool) {
	block := n.ChildByFieldName("consequence")
	if block == nil {
		return 0, g, false
	}
	stmts := []*ts.Node{block}
	if k := block.Kind(); k == "block" || k == "statement_block" {
		stmts = nil
		for i := range block.NamedChildCount() {
			c := block.NamedChild(i)
			if c.Kind() != "statement_list" {
				stmts = append(stmts, c)
				continue
			}
			for j := range c.NamedChildCount() {
				stmts = append(stmts, c.NamedChild(j))
			}
		}
		stmts = slices.DeleteFunc(stmts, func(c *ts.Node) bool { return c.Kind() == "comment" })
	}
	if len(stmts) != 1 || !jumps[stmts[0].Kind()] {
		return 0, g, false
	}
	st, row := stmts[0], n.StartPosition().Row
	if st.StartPosition().Row == row || st.EndPosition().Row != st.StartPosition().Row {
		return 0, g, false
	}
	start := uint(bytes.LastIndexByte(f.src[:n.StartByte()], '\n') + 1)
	end := uint(len(f.src))
	if i := bytes.IndexByte(f.src[n.EndByte():], '\n'); i >= 0 {
		end = n.EndByte() + uint(i)
	}
	if strings.TrimSpace(f.strip(n.EndByte(), end)) != "" {
		return 0, g, false
	}
	var parts []string
	for l := range strings.Lines(f.strip(start, n.EndByte())) {
		if t := strings.TrimSpace(l); t != "" && parts == nil {
			parts = append(parts, strings.TrimRight(l, " \t\r\n"))
		} else if t != "" {
			parts = append(parts, t)
		}
	}
	if len(parts) != 2 && (len(parts) != 3 || parts[2] != "}") {
		return 0, g, false
	}
	text := strings.Join(parts, " ")
	if len(strings.TrimLeft(text, " \t")) > 120 {
		return 0, g, false
	}
	return int(row) + 1, guard{lastLine(n), text}, true
}

// strip is f's source from byte from to byte to with its comments cut. A
// comment's line breaks stay. A comment after code goes with the white
// space before it, a comment before code with the white space after it,
// and one between two words leaves a space.
func (f *file) strip(from, to uint) string {
	var b []byte
	at := from
	i, _ := slices.BinarySearchFunc(f.comments, from, func(c [2]uint, x uint) int { return cmp.Compare(c[1], x+1) })
	for _, c := range f.comments[i:] {
		if c[0] >= to {
			break
		}
		lo, hi := max(c[0], at), min(c[1], to)
		b = append(b, f.src[at:lo]...)
		if lead := b[bytes.LastIndexByte(b, '\n')+1:]; len(bytes.Trim(lead, " \t")) == 0 {
			for hi < to && (f.src[hi] == ' ' || f.src[hi] == '\t') {
				hi++
			}
		} else {
			b = bytes.TrimRight(b, " \t")
		}
		b = append(b, bytes.Repeat([]byte("\n"), bytes.Count(f.src[lo:hi], []byte("\n")))...)
		if len(b) > 0 && !space(b[len(b)-1]) && hi < to && !space(f.src[hi]) {
			b = append(b, ' ')
		}
		at = hi
	}
	return string(append(b, f.src[at:to]...))
}

func space(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

// codeLines is f's source by line with its comments cut and the white
// space at each line's end trimmed. keep is false for a line with nothing
// left. A line that ends inside a string stays as it is.
func (f *file) codeLines() (ls []string, keep []bool) {
	raw := strings.Split(f.strip(0, uint(len(f.src))), "\n")
	ls, keep = make([]string, len(raw)), make([]bool, len(raw))
	for i, l := range raw {
		ls[i] = strings.TrimRight(l, " \t\r")
		keep[i] = ls[i] != ""
	}
	for _, r := range f.strings {
		for i := r[0]; i < r[1] && i < len(raw); i++ {
			ls[i], keep[i] = raw[i], true
		}
	}
	return ls, keep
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
func (f *file) code(p, head string, chunks []chunk, read string) string {
	type line struct {
		at   int
		text string
	}
	ls, keep := f.codeLines()
	var b strings.Builder
	b.WriteString(head)
	for k, c := range chunks {
		var lines []line
		size := 0
		for l := c.first; l <= c.last; l++ {
			at, s := l, ""
			if g, ok := f.guards[l]; ok && g.last <= c.last {
				s, l = fmt.Sprintf("\n%d-%d\t%s", l, g.last, g.text), g.last
			} else if l <= len(ls) && keep[l-1] {
				s = fmt.Sprintf("\n%d\t%s", l, ls[l-1])
			} else {
				continue
			}
			lines = append(lines, line{at, s})
			size += len(s)
		}
		more := ""
		if k < len(chunks)-1 {
			more = nextPage(p, Code, chunks[k+1].i)
		}
		if b.Len()+size+len(compactNote)+len(more) <= Limit {
			for _, l := range lines {
				b.WriteString(l.text)
			}
			continue
		}
		if k > 0 {
			return b.String() + compactNote + nextPage(p, Code, c.i)
		}
		cutAt := func(l int) string {
			return fmt.Sprintf("\nCut at line %d of %s:%d-%d. Read lines %d-%d with %s.", l, p, c.decl.First, c.decl.Last, l, c.decl.Last, read)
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
func (f *file) codeOutline(p, head string, from int, read string) (string, error) {
	switch {
	case len(f.decls) == 0:
		return "", noDecl(p, read)
	case from > len(f.decls):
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
	return f.code(p, head, chunks, read), nil
}
