// Package codemap indexes the declarations of Go, TypeScript, JavaScript and
// Python code with tree-sitter and prints outlines of them for agents.
package codemap

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"io/fs"
	"iter"
	"os"
	"path"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/inroot"
	ts "github.com/tree-sitter/go-tree-sitter"
)

// Decl is one declaration: a function, a method, a type, or a const or
// var declaration. A group with several names is one Decl whose Name
// joins them ("Max, min").
type Decl struct {
	Path        string // slash path from the root
	First, Last int    // lines of the declaration, its doc comment left out
	Kind        string // "func", "method", "type", "const", "var"
	Recv        string // a method's type name, without "*"
	Name        string
	Sig         string // the declaration text at detail "signatures"
	Doc         string // the doc comment's first line
	Test        bool   // in a test file
	Used        int    // the number of other declarations outside tests that refer to it by rules 1 to 3
	UsedByName  int    // the number that refer to it only by name, rule 4
	self        string // a Go method's receiver name
	head        string // the declaration text up to its name
	top         int    // the first line of its doc comment, else First
}

type Detail string

const (
	Names      Detail = "names"
	Signatures Detail = "signatures"
	Docs       Detail = "docs"
	Code       Detail = "code"
	Limit             = 6000
)

// An index holds at most maxCode bytes of code, the files outline reads
// and go.mod, maxFiles files, maxDecls declarations and maxRefs
// references. Dir and Tar read another file for its line count while
// maxOther bytes of such files last. The index leaves out a code file
// over maxParse bytes, as its syntax tree would take about 90 bytes of C
// memory a node, a node as small as a byte or two, and one whose parse and
// query take over fileTime.
var (
	maxCode  = 32 << 20
	maxFiles = 20000
	maxDecls = 250000
	maxRefs  = 1000000
	maxParse = 512 << 10
	fileTime = 2 * time.Second
)

const maxOther = 4 << 20

// Refusal is a result that tells the agent the state and the fitting action.
type Refusal struct{ Text string }

func (r *Refusal) Error() string { return r.Text }

// Index holds every file it was built from and the declarations of the
// supported ones.
type Index struct {
	// Read names the read call's arguments in the texts that point to it;
	// Build sets the sandbox read's.
	Read  string
	files map[string]*file
	paths []string          // every file's path, sorted
	mods  map[string]string // a go.mod's directory to its module path
	refs  []Ref
	over  string // the limit the tree passed, or ""
}

type file struct {
	lang     *lang // nil when outline does not read the language
	test     bool
	lines    int
	errLine  int     // the line of the first syntax error, or 0
	decls    []*Decl // in source order, an enclosing declaration first
	refs     []ref
	imports  []imp
	src      []byte
	comments [][2]uint     // byte ranges, behaviour-free comments only
	guards   map[int]guard // by first line
	strings  [][2]int      // the rows, from 0, that end inside a string
	left     string        // why the index leaves the file out, or ""
}

// Build indexes files, a sequence of slash paths and their contents. A nil
// content is a file other than code that the reader did not read: its
// lines are not known. Build stops at the first file past a limit, or when
// ctx ends, and the index then answers every query with the refusal that
// names it: for ctx, its cause.
func Build(ctx context.Context, files iter.Seq2[string, []byte]) *Index {
	x := &Index{Read: "offset and limit", files: map[string]*file{}, mods: map[string]string{}}
	query := map[*lang]*ts.Query{}
	for _, l := range langs {
		src, err := queries.ReadFile("queries/" + l.query)
		if err != nil {
			panic(err)
		}
		q, qerr := ts.NewQuery(l.grammar, string(src))
		if qerr != nil {
			panic(l.query + ": " + qerr.Error())
		}
		defer q.Close()
		query[l] = q
	}
	type job struct {
		path string
		src  []byte
		f    *file
	}
	jobs := make(chan job)
	var wg sync.WaitGroup
	var decls, refs atomic.Int64
	// A parser's C memory comes from its thread's malloc arena: one thread
	// per parser, and at most 8 parsers, keep the peak near 200 MB.
	for range min(runtime.GOMAXPROCS(0), 8) {
		wg.Go(func() {
			runtime.LockOSThread()
			p := ts.NewParser()
			defer p.Close()
			c := ts.NewQueryCursor()
			defer c.Close()
			// A match stays open over the subtree it starts in, so a chain of
			// 16,000 calls would cost time by the square of its depth. The code
			// repository's deepest match starts above level 48.
			depth := uint(256)
			c.SetMaxStartDepth(&depth)
			for j := range jobs {
				end := time.Now().Add(fileTime)
				if d, ok := ctx.Deadline(); ok && d.Before(end) {
					end = d
				}
				j.f.parse(p, c, query[j.f.lang], j.path, j.src, end)
				decls.Add(int64(len(j.f.decls)))
				refs.Add(int64(len(j.f.refs)))
			}
		})
	}
	code := 0
	for p, src := range files {
		if whole(p) {
			code += len(src)
		}
		x.over = limit(ctx, len(x.paths)+1, code, int(decls.Load()), int(refs.Load()))
		if x.over != "" {
			break
		}
		f := &file{lang: langOf(p), lines: -1}
		if src != nil {
			f.lines = bytes.Count(src, []byte("\n"))
			if len(src) > 0 && src[len(src)-1] != '\n' {
				f.lines++
			}
		}
		x.files[p] = f
		x.paths = append(x.paths, p)
		if path.Base(p) == "go.mod" {
			x.mods[path.Dir(p)] = modPath(src)
		}
		switch {
		case f.lang == nil:
		case len(src) > maxParse:
			f.left = fmt.Sprintf("it is over %d KiB", maxParse>>10)
		default:
			f.src, f.test = src, f.lang.test(path.Base(p))
			jobs <- job{p, src, f}
		}
	}
	close(jobs)
	wg.Wait()
	if x.over == "" {
		x.over = limit(ctx, len(x.paths), code, int(decls.Load()), int(refs.Load()))
	}
	if x.over != "" {
		x.files, x.paths, x.mods = nil, nil, nil
		return x
	}
	slices.Sort(x.paths)
	x.link(ctx)
	if ctx.Err() != nil {
		x.over, x.files, x.paths, x.refs = limit(ctx, 0, 0, 0, 0), nil, nil, nil
	}
	return x
}

// limit is the state and the limit of the first limit that files, code
// bytes, declarations and references pass, or "".
func limit(ctx context.Context, files, code, decls, refs int) string {
	holds := func(over, unit string) string {
		return fmt.Sprintf("the tree holds over %s %s: outline and uses index up to %s %s", over, unit, over, unit)
	}
	switch {
	case ctx.Err() != nil:
		return context.Cause(ctx).Error() + ": outline and uses stop there"
	case files > maxFiles:
		return holds(thousands(maxFiles), "files")
	case code > maxCode:
		return holds(strconv.Itoa(maxCode>>20), "MiB of code")
	case decls > maxDecls:
		return holds(thousands(maxDecls), "declarations")
	case refs > maxRefs:
		return holds(thousands(maxRefs), "references")
	}
	return ""
}

// thousands is n with a comma between each group of three digits.
func thousands(n int) string {
	s := strconv.Itoa(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

// tooBig refuses a query on an index whose tree passed a limit.
func (x *Index) tooBig() error {
	return &Refusal{fmt.Sprintf("%s. grep it, and read ranges with %s.", x.over, x.Read)}
}

// badPath reports whether a reader leaves out the file at p: a path over
// 4096 bytes or 100 elements, or one with a control character, which a
// result would print as it is.
func badPath(p string) bool {
	return len(p) > 4096 || strings.Count(p, "/") >= 100 || strings.ContainsFunc(p, unicode.IsControl)
}

// whole reports whether the file at p is code, which a reader reads whole.
func whole(p string) bool { return langOf(p) != nil || path.Base(p) == "go.mod" }

// others counts the bytes a reader has read of files other than code.
type others int64

// read reports whether a reader reads the file at p of size bytes: code
// always, another file while maxOther bytes last.
func (o *others) read(p string, size int64) bool {
	if whole(p) {
		return true
	}
	if int64(*o)+size > maxOther {
		return false
	}
	*o += others(size)
	return true
}

// Dir reads the files under root until ctx ends: no directory named
// vendor, node_modules or testdata below root, none whose name starts with
// a dot, no file over 1 MiB or with a path badPath refuses, and nothing
// outside root.
func Dir(ctx context.Context, root string) iter.Seq2[string, []byte] {
	return func(yield func(string, []byte) bool) {
		r, err := os.OpenRoot(root)
		if err != nil {
			return
		}
		defer r.Close()
		fsys := inroot.FS(r)
		var o others
		_ = fs.WalkDir(fsys, ".", func(p string, e fs.DirEntry, err error) error {
			switch {
			case ctx.Err() != nil:
				return fs.SkipAll
			case err != nil:
				return nil
			case e.IsDir():
				if p != "." && (skipDir(e.Name()) || badPath(p)) {
					return fs.SkipDir
				}
				return nil
			case !e.Type().IsRegular() || badPath(p):
				return nil
			}
			info, err := e.Info()
			if err != nil || info.Size() > 1<<20 {
				return nil
			}
			var src []byte
			if o.read(p, info.Size()) {
				if src, err = fs.ReadFile(fsys, p); err != nil {
					return nil
				}
			}
			if !yield(p, src) {
				return fs.SkipAll
			}
			return nil
		})
	}
}

// skipDir reports whether Dir and Tar leave out a directory named n.
func skipDir(n string) bool {
	return n == "vendor" || n == "node_modules" || n == "testdata" || strings.HasPrefix(n, ".")
}

// parse reads the declarations, references and imports of the file at
// filePath. Past end, it stops, and the index leaves the file out. The
// parser and the query cursor stop at their own timeout, which ends at end
// or just after, so a stop is late. The binding's progress callbacks are
// not used: the query cursor's would run after the Go memory that holds it
// is gone, and the parser's options are never freed.
func (f *file) parse(p *ts.Parser, c *ts.QueryCursor, q *ts.Query, filePath string, src []byte, end time.Time) {
	late := func() bool { return !time.Now().Before(end) }
	// rounded up, and at least 1, since 0 is no timeout
	left := func() uint64 { return uint64(max((time.Until(end) + time.Microsecond - 1).Microseconds(), 1)) }
	if err := p.SetLanguage(f.lang.grammar); err != nil {
		panic(err)
	}
	// a cancelled parse answers nil
	tree := p.ParseWithOptions(func(i int, _ ts.Point) []byte {
		if i < len(src) {
			return src[i:]
		}
		return nil
	}, nil, &ts.ParseOptions{ProgressCallback: func(ts.ParseState) bool { return late() }})
	slow := func() {
		*f = file{lang: f.lang, test: f.test, lines: f.lines, left: "indexing it took over " + fileTime.String()}
	}
	if tree == nil {
		p.Reset()
		slow()
		return
	}
	defer tree.Close()
	defer func() {
		if late() {
			slow()
		}
	}()
	root := tree.RootNode()
	if root.HasError() {
		f.errLine = min(errLine(tree.Walk()), f.lines)
	}

	type found struct {
		d          *Decl
		start, end uint
		names      []string
	}
	var all []*found
	byNode := map[uintptr]*found{}
	var refs []ref
	var ifs []ts.Node
	refAt := map[uintptr]int{}
	capture := q.CaptureNames()
	c.SetTimeoutMicros(left())
	ms := c.Matches(q, root, src)
	for m := ms.Next(); m != nil && !late(); m = ms.Next() {
		var def, name, body, qual, rn *ts.Node
		kind := ""
		for _, cp := range m.Captures {
			n := cp.Node
			switch cn := capture[cp.Index]; {
			case strings.HasPrefix(cn, "def."):
				kind, def = cn[len("def."):], &n
			case strings.HasPrefix(cn, "ref."):
				rn = &n
			case cn == "import":
				f.imports = append(f.imports, imports(&n, src)...)
			case cn == "comment":
				// a directive such as //go:embed carries behaviour
				if s, e := n.StartByte(), n.EndByte(); !directive(string(src[s:min(e, s+64)])) {
					f.comments = append(f.comments, [2]uint{s, e})
				}
			case cn == "guard":
				ifs = append(ifs, n)
			case cn == "string":
				if s, e := int(n.StartPosition().Row), int(n.EndPosition().Row); e > s {
					f.strings = append(f.strings, [2]int{s, e})
				}
			case cn == "name":
				name = &n
			case cn == "body":
				body = &n
			case cn == "qualifier":
				qual = &n
			}
		}
		if rn != nil {
			r := ref{name: rn.Utf8Text(src), line: int(rn.StartPosition().Row) + 1, at: rn.StartByte()}
			if qual != nil {
				r.qual = qualText(qual, src)
			}
			// a qualified Go type also matches the plain type pattern
			if i, ok := refAt[rn.Id()]; !ok {
				refAt[rn.Id()] = len(refs)
				refs = append(refs, r)
			} else if r.qual != "" {
				refs[i] = r
			}
			continue
		}
		if def == nil || name == nil {
			continue
		}
		// A Go type spec or a JavaScript declarator in a group is a
		// declaration of its own; a lone one stands for its whole statement.
		n, lead := *def, ""
		docAt := &n
		switch up := n.Parent(); {
		case up == nil:
		case up.Kind() == "type_declaration":
			if up.Child(1).Kind() == "(" {
				lead = "type "
			} else {
				n = *up
			}
		case n.Kind() == "variable_declarator":
			stmt := up
			if top := up.Parent(); top != nil && top.Kind() == "export_statement" {
				stmt = top
			}
			var first *ts.Node
			count := 0
			for i := range up.NamedChildCount() {
				if c := up.NamedChild(i); c.Kind() == "variable_declarator" {
					if first == nil {
						first = c
					}
					count++
				}
			}
			if count == 1 {
				n = *stmt
			} else {
				lead = oneLine(src[stmt.StartByte():first.StartByte()]) + " "
				docAt = stmt
			}
		}
		d := &Decl{
			Path:  filePath,
			First: int(n.StartPosition().Row) + 1,
			Last:  lastLine(&n),
			Kind:  kind,
			Test:  f.test,
		}
		d.Doc, d.top = doc(src, docAt, body, f.lang.docInBody)
		if qual != nil {
			d.Recv = qual.Utf8Text(src)
		}
		if rc := n.ChildByFieldName("receiver"); rc != nil && rc.NamedChildCount() > 0 {
			if rv := rc.NamedChild(0).ChildByFieldName("name"); rv != nil {
				d.self = rv.Utf8Text(src)
			}
		}
		d.Sig = declText(src, &n, body, lead, d.room())
		d.head = cut(lead+oneLine(src[n.StartByte():name.EndByte()]), d.room())
		nf := &found{d, n.StartByte(), n.EndByte(), []string{name.Utf8Text(src)}}
		switch old := byNode[n.Id()]; {
		case old == nil:
			byNode[n.Id()] = nf
			all = append(all, nf)
		case old.d.Kind == kind:
			if !slices.Contains(old.names, nf.names[0]) {
				old.names = append(old.names, nf.names[0])
			}
		case old.d.Kind == "const" || old.d.Kind == "var":
			// a function bound to a const or var is a function
			*old = *nf
		}
	}

	slices.SortFunc(f.comments, func(a, b [2]uint) int { return cmp.Compare(a[0], b[0]) })
	for _, n := range ifs {
		if late() {
			return
		}
		if first, g, ok := f.fold(&n); ok {
			if f.guards == nil {
				f.guards = map[int]guard{}
			}
			f.guards[first] = g
		}
	}
	slices.SortFunc(all, func(a, b *found) int {
		return cmp.Or(cmp.Compare(a.start, b.start), cmp.Compare(b.end, a.end))
	})
	for _, fd := range all {
		d := fd.d
		d.Name = strings.Join(fd.names, ", ")
		if len(fd.names) > 1 {
			d.Sig, d.head = d.names(), d.names()
		}
		f.decls = append(f.decls, d)
	}
	// One pass over the refs and the nested declarations, both by start,
	// with the declarations open at a ref on a stack, the innermost on top.
	slices.SortStableFunc(refs, func(a, b ref) int { return cmp.Compare(a.at, b.at) })
	var open []*found
	next, steps := 0, 0
	for _, r := range refs {
		for ; next < len(all) && all[next].start <= r.at; next++ {
			for len(open) > 0 && open[len(open)-1].end <= all[next].start {
				open, steps = open[:len(open)-1], steps+1
			}
			open, steps = append(open, all[next]), steps+1
		}
		for len(open) > 0 && open[len(open)-1].end <= r.at {
			open, steps = open[:len(open)-1], steps+1
		}
		if len(open) > 0 {
			r.from = open[len(open)-1].d
			f.refs = append(f.refs, r)
		}
	}
	stackSteps.Add(int64(steps))
}

// stackSteps counts the pushes and pops of the pass that finds each ref's
// declaration, which a test holds linear.
var stackSteps atomic.Int64

// qualText is the qualifier n as written when it is a name or a chain of
// names (a.b.c) within 256 bytes. Else it is its first name and ".()",
// which still names an import (time.Now().IsZero()) but no own type, and
// "()" without a first name. A call chain such as b().A().A() would
// otherwise copy all calls before each one.
func qualText(n *ts.Node, src []byte) string {
	s, e := n.StartByte(), n.EndByte()
	i := s
	for i < e && i-s < 256 && (src[i] == '.' || src[i] == '_' || src[i] == '$' || src[i] >= 0x80 ||
		'a' <= src[i] && src[i] <= 'z' || 'A' <= src[i] && src[i] <= 'Z' || '0' <= src[i] && src[i] <= '9') {
		i++
	}
	if i == e {
		return string(src[s:e])
	}
	if root, _, _ := strings.Cut(string(src[s:i]), "."); root != "" {
		return root + ".()"
	}
	return "()"
}

// errLine is the line of the first ERROR or MISSING node under the
// cursor's node, or 0. It walks into nodes that hold an error only, in
// order, a step a node.
func errLine(c *ts.TreeCursor) int {
	defer c.Close()
	for {
		n := c.Node()
		if n.IsError() || n.IsMissing() {
			return int(n.StartPosition().Row) + 1
		}
		if (n.HasError() || n.IsMissing()) && c.GotoFirstChild() {
			continue
		}
		for !c.GotoNextSibling() {
			if !c.GotoParent() {
				return 0
			}
		}
	}
}

// lastLine is the line n ends on. An end at the start of a later line, as
// an unclosed block at the end of a file has, ends on the line before.
func lastLine(n *ts.Node) int {
	if e := n.EndPosition(); e.Column == 0 && e.Row > n.StartPosition().Row {
		return int(e.Row)
	}
	return int(n.EndPosition().Row) + 1
}

// declText is the source from n's start to its body, or the whole of n
// with no body, on one line within room bytes.
func declText(src []byte, n, body *ts.Node, lead string, room int) string {
	end := n.EndByte()
	if body != nil {
		end = body.StartByte()
		for s := body.PrevSibling(); s != nil; s = s.PrevSibling() {
			if !s.IsExtra() {
				end = s.EndByte()
				break
			}
		}
	}
	return cut(lead+oneLine(src[n.StartByte():end]), room)
}

// doc is the first line of n's doc: the comment lines right above n
// without directives, or with inBody the string that opens its body. top
// is the first line of those comment lines, else n's first line.
func doc(src []byte, n, body *ts.Node, inBody bool) (text string, top int) {
	top = int(n.StartPosition().Row) + 1
	if inBody {
		if body == nil {
			return "", top
		}
		for i := range body.NamedChildCount() {
			st := body.NamedChild(i)
			if st.Kind() == "comment" {
				continue
			}
			if s := st.NamedChild(0); st.Kind() == "expression_statement" && s != nil && s.Kind() == "string" {
				for j := range s.NamedChildCount() {
					if c := s.NamedChild(j); c.Kind() == "string_content" {
						return docLine(c.Utf8Text(src)), top
					}
				}
			}
			return "", top
		}
		return "", top
	}
	var block []*ts.Node
	row := n.StartPosition().Row
	for c := n.PrevSibling(); c != nil && c.Kind() == "comment" && c.EndPosition().Row+1 >= row; c = c.PrevSibling() {
		if code := c.PrevSibling(); code != nil && code.EndPosition().Row == c.StartPosition().Row {
			break
		}
		block, row = append(block, c), c.StartPosition().Row
	}
	top = int(row) + 1
	for _, c := range slices.Backward(block) {
		if t := c.Utf8Text(src); !directive(t) {
			if l := docLine(t); l != "" {
				return l, top
			}
		}
	}
	return "", top
}

// directive reports whether the comment c has the form of a Go directive,
// such as //go:generate or //nolint:errcheck.
func directive(c string) bool {
	word, after, ok := strings.Cut(strings.TrimPrefix(c, "//"), ":")
	lower := func(s string) bool { return s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789") == "" }
	return ok && strings.HasPrefix(c, "//") && lower(word) && after != "" && lower(after[:1])
}

// docLine is the first line of text in a comment or string.
func docLine(s string) string {
	for _, m := range []string{"/**", "/*", "//", "#"} {
		if strings.HasPrefix(s, m) {
			s = s[len(m):]
			break
		}
	}
	for line := range strings.Lines(strings.TrimSuffix(s, "*/")) {
		if line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "*")); line != "" {
			return cut(line, 200)
		}
	}
	return ""
}

func oneLine(b []byte) string { return strings.Join(strings.Fields(string(b)), " ") }

// cut keeps s within n bytes, marked "..." when cut.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	i := n - 3
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i] + "..."
}
