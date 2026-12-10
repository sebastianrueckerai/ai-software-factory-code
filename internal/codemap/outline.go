package codemap

import (
	"cmp"
	"fmt"
	"io/fs"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

// Outline prints the declarations of the file at p, from item from on,
// within Limit bytes. With p as "path:line" it prints the declaration
// that holds the line. With p as a directory it prints the directory's
// parts of spec 5.1 and the declarations of its subtree, most used first.
// Detail Code prints a file's or a declaration's lines in compact form.
func (x *Index) Outline(p string, d Detail, from int) (string, error) {
	if x.over != "" {
		return "", x.tooBig()
	}
	switch d {
	case "":
		d = Signatures
	case Names, Signatures, Docs, Code:
	default:
		return "", &Refusal{"detail is names, signatures, docs or code."}
	}
	from = max(from, 1)
	p, line := pathLine(p)
	clean := path.Clean(p)
	f := x.files[clean]
	if f == nil && line == 0 && fs.ValidPath(clean) {
		if sub := x.under(clean); len(sub) > 0 && d == Code {
			return "", &Refusal{fmt.Sprintf("code needs a file or path:line. %s is a directory.", dirLabel(clean))}
		} else if len(sub) > 0 {
			return x.dirOutline(clean, sub, d, from)
		}
	}
	if !fs.ValidPath(clean) || f == nil {
		return "", &Refusal{x.noFile(p, clean)}
	}
	if f.lang == nil {
		has := "has " + textutil.Plural(f.lines, "line", "lines")
		if f.lines < 0 {
			has = "is none of these"
		}
		return "", &Refusal{fmt.Sprintf("outline reads %s. %s %s: read it with %s, or grep it.", langNames(), clean, has, x.Read)}
	}
	if f.left != "" {
		return "", x.leftOut(clean, f.left)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s, %s", clean, textutil.Plural(f.lines, "line", "lines"), textutil.Plural(len(f.decls), "declaration", "declarations"))
	if f.errLine > 0 {
		fmt.Fprintf(&b, ", syntax errors at line %d", f.errLine)
	}

	if line > 0 {
		in, err := f.at(clean, line, x.Read)
		if err != nil {
			return "", err
		}
		if d == Code {
			return f.code(clean, clean+":"+strings.TrimPrefix(in.line(Signatures), "  "), []chunk{{0, in, in.First, in.Last}}, x.Read), nil
		}
		return b.String() + "\n" + in.line(d), nil
	}
	if d == Code {
		return f.codeOutline(clean, b.String(), from, x.Read)
	}

	s, _, err := page(Limit-b.Len(), clean, d, from, len(f.decls), func(i int) string { return f.decls[i-1].line(d) })
	if err != nil {
		return "", err
	}
	return b.String() + s, nil
}

// leftOut refuses the file at p, which the index leaves out because of why.
func (x *Index) leftOut(p, why string) error {
	return &Refusal{fmt.Sprintf("outline and uses leave out %s: %s. read it with %s, or grep it.", p, why, x.Read)}
}

// pathLine splits s as path:line or path:first-last, the form every result
// line names code by, into the path and the line. line is 0 for a path.
func pathLine(s string) (string, int) {
	i := strings.LastIndexByte(s, ':')
	if i < 0 {
		return s, 0
	}
	first, _, _ := strings.Cut(s[i+1:], "-")
	if n, err := strconv.Atoi(first); err == nil && n > 0 {
		return s[:i], n
	}
	return s, 0
}

// nextPage is the line with the outline call for the page of p at detail d
// that starts at item from.
func nextPage(p string, d Detail, from int) string {
	if d == Signatures {
		return fmt.Sprintf("\nNext: outline path %q, from %d.", p, from)
	}
	return fmt.Sprintf("\nNext: outline path %q, detail %q, from %d.", p, d, from)
}

// page is items from to n of a list, each on a new line, as many as fit in
// room bytes with the Next line for the rest. last is the last item shown.
func page(room int, p string, d Detail, from, n int, item func(i int) string) (s string, last int, err error) {
	if from > 1 && from > n {
		return "", 0, pastLast(n, from)
	}
	reserve := len(nextPage(p, d, n))
	var b strings.Builder
	for i := from; i <= n; i++ {
		line := "\n" + item(i)
		// the first item goes in whatever its size, so that Next moves on
		if i > from && (b.Len()+len(line) > room || i < n && b.Len()+len(line)+reserve > room) {
			return b.String() + nextPage(p, d, i), i - 1, nil
		}
		b.WriteString(line)
	}
	return b.String(), n, nil
}

func pastLast(n, from int) error {
	return &Refusal{fmt.Sprintf("%s, from %d is past the last.", textutil.Plural(n, "item", "items"), from)}
}

// under is the sorted paths of the files below the directory dir.
func (x *Index) under(dir string) []string {
	if dir == "." {
		return x.paths
	}
	lo, _ := slices.BinarySearch(x.paths, dir+"/")
	hi := lo
	for hi < len(x.paths) && strings.HasPrefix(x.paths[hi], dir+"/") {
		hi++
	}
	return x.paths[lo:hi]
}

// dirOutline prints the directory dir whose files are sub. Tests are left
// out of every part.
func (x *Index) dirOutline(dir string, sub []string, d Detail, from int) (string, error) {
	pre := dir + "/"
	if dir == "." {
		pre = ""
	}
	in := func(dd string) bool { return dir == "." || dd == dir || strings.HasPrefix(dd, pre) }
	// unit is dir itself or the direct subdirectory of dir that holds dd.
	unit := func(dd string) string {
		if dd == dir {
			return dir
		}
		rel := strings.TrimPrefix(dd, pre)
		if i := strings.IndexByte(rel, '/'); i >= 0 {
			rel = rel[:i]
		}
		return pre + rel
	}
	label := func(u string) string {
		if u == dir {
			return dirLabel(dir)
		}
		return strings.TrimPrefix(u, pre) + "/"
	}

	var src, tests []string
	supported := false
	for _, p := range sub {
		if f := x.files[p]; f.lang != nil {
			supported = true
			switch {
			case !f.test:
				src = append(src, p)
			case path.Dir(p) == dir:
				tests = append(tests, fmt.Sprintf("%s %d", path.Base(p), len(f.decls)))
			}
		}
	}
	if !supported {
		return "", &Refusal{fmt.Sprintf("outline reads %s. %s has %s and none is one of these: read them, or grep them.",
			langNames(), dirLabel(dir), textutil.Plural(len(sub), "file", "files"))}
	}

	perLang, subs := map[string]int{}, map[string]int{}
	lines, decls, left := 0, 0, 0
	var files []string
	var ranked []*Decl
	links := map[string]map[string]bool{}
	imports, importedBy := map[string]bool{}, map[string]bool{}
	for _, p := range src {
		f := x.files[p]
		perLang[f.lang.name]++
		lines += f.lines
		decls += len(f.decls)
		if f.left != "" {
			left++
		}
		if u := unit(path.Dir(p)); u == dir {
			files = append(files, fmt.Sprintf("%s %d", path.Base(p), len(f.decls)))
		} else {
			subs[u]++
		}
		for _, dc := range f.decls {
			if dc.Kind != "const" && dc.Kind != "var" {
				ranked = append(ranked, dc)
			}
		}
		for _, m := range f.imports {
			switch {
			case m.dir == "":
			case !in(m.dir):
				imports[m.dir] = true
			case unit(path.Dir(p)) != unit(m.dir):
				if links[unit(path.Dir(p))] == nil {
					links[unit(path.Dir(p))] = map[string]bool{}
				}
				links[unit(path.Dir(p))][unit(m.dir)] = true
			}
		}
	}
	for _, p := range x.paths {
		if f := x.files[p]; f.lang != nil && !f.test && !in(path.Dir(p)) {
			for _, m := range f.imports {
				if m.dir != "" && in(m.dir) {
					importedBy[path.Dir(p)] = true
				}
			}
		}
	}

	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s", dirLabel(dir), textutil.Plural(len(src), "file", "files"))
	var per []string
	for _, l := range langs {
		if n := perLang[l.name]; n > 0 {
			per = append(per, fmt.Sprintf("%d %s", n, l.name))
			perLang[l.name] = 0 // the TSX row shares TypeScript's name
		}
	}
	if len(per) > 0 {
		b.WriteString(" (" + strings.Join(per, ", ") + ")")
	}
	fmt.Fprintf(&b, ", %s, %s (without tests)", textutil.Plural(lines, "line", "lines"), textutil.Plural(decls, "declaration", "declarations"))
	if left > 0 {
		fmt.Fprintf(&b, "\n%s left out: too large or too slow to index. Outlining one says which.", textutil.Plural(left, "file", "files"))
	}

	// Each part is cut so that the head stays well within Limit.
	var dirs []string
	for _, u := range slices.Sorted(maps.Keys(subs)) {
		dirs = append(dirs, label(u)+" "+textutil.Plural(subs[u], "file", "files"))
	}
	if len(dirs) > 0 {
		b.WriteString("\n" + list("dirs: ", dirs, 500))
	}
	if len(files) > 0 {
		b.WriteString("\n" + list("files: ", files, 500))
	}
	if len(tests) > 0 {
		b.WriteString("\n" + list("tests: ", tests, 500))
	}
	if len(links) > 0 {
		srcs := slices.Sorted(maps.Keys(links))
		slices.SortStableFunc(srcs, func(u, v string) int { return cmp.Compare(len(links[v]), len(links[u])) })
		b.WriteString("\nlinks:")
		for i, u := range srcs {
			if i == 20 {
				fmt.Fprintf(&b, "\n  and %d more: outline a subdirectory.", len(srcs)-20)
				break
			}
			var to []string
			for _, t := range slices.Sorted(maps.Keys(links[u])) {
				to = append(to, label(t))
			}
			b.WriteString("\n" + list("  "+label(u)+" -> ", to, 140))
		}
	}
	for _, part := range []struct {
		head string
		dirs map[string]bool
	}{{"imports: ", imports}, {"imported by: ", importedBy}} {
		if len(part.dirs) > 0 {
			var ds []string
			for _, dd := range slices.Sorted(maps.Keys(part.dirs)) {
				ds = append(ds, dirLabel(dd))
			}
			b.WriteString("\n" + list(part.head, ds, 500))
		}
	}

	slices.SortStableFunc(ranked, func(u, v *Decl) int {
		return cmp.Or(cmp.Compare(v.Used, u.Used), cmp.Compare(v.UsedByName, u.UsedByName), strings.Compare(u.Path, v.Path), cmp.Compare(u.First, v.First))
	})
	n := len(ranked)
	head := fmt.Sprintf("\nmost used, %d-%d of %d:", from, n, n)
	s, last, err := page(Limit-b.Len()-len(head), dir, d, from, n, func(i int) string {
		dc := ranked[i-1]
		s := fmt.Sprintf("  %d  %s  %s:%d-%d  %s", i, dc.used(), dc.Path, dc.First, dc.Last, dc.text(d))
		if d == Docs && dc.Doc != "" {
			s += "\n      " + dc.Doc
		}
		return s
	})
	if err != nil {
		return "", err
	}
	if n > 0 {
		fmt.Fprintf(&b, "\nmost used, %d-%d of %d:%s", from, last, n, s)
	}
	return b.String(), nil
}

// dirLabel is "." for the root and the path with "/" for any other directory.
func dirLabel(dir string) string {
	if dir == "." {
		return dir
	}
	return dir + "/"
}

// list is head and items joined by ", ", ending in ", ..." where the line
// would pass n bytes.
func list(head string, items []string, n int) string {
	if s := head + strings.Join(items, ", "); len(s) <= n {
		return s
	}
	s := head + items[0]
	for _, it := range items[1:] {
		if len(s)+len(", ")+len(it)+len(", ...") > n {
			break
		}
		s += ", " + it
	}
	return s + ", ..."
}

func noDecl(p, read string) error {
	return &Refusal{fmt.Sprintf("%s has no declaration: read it with %s.", p, read)}
}

// noFile refuses a path that is no file of the index: a directory, or a
// path that is not in the tree, with the paths nearest to it.
func (x *Index) noFile(asked, clean string) string {
	if fs.ValidPath(clean) && len(x.under(clean)) > 0 {
		return dirLabel(clean) + " is a directory: send a file's path:line."
	}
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
	return fmt.Sprintf("no %s in the tree.", echo(asked)) + near(clean, cands, cands)
}

// echo is s from the agent as a refusal quotes it: cut at 200 bytes.
func echo(s string) string { return strconv.Quote(textutil.Truncate(s, 200)) }

// near is " Near: " and the labels of the up to three keys nearest to s,
// the first nearest first, or "".
func near(s string, keys, labels []string) string {
	best, out := -1, []string(nil)
	for i, k := range keys {
		switch d := editDistance(s, k); {
		case best < 0 || d < best:
			best, out = d, []string{labels[i]}
		case d == best && len(out) < 3:
			out = append(out, labels[i])
		}
	}
	if len(out) == 0 {
		return ""
	}
	return " Near: " + strings.Join(out, ", ") + "."
}

// at is the innermost declaration of the file at p whose range or doc
// comment holds line, or the refusal that names the nearest.
func (f *file) at(p string, line int, read string) (*Decl, error) {
	var in, near *Decl
	for _, dc := range f.decls {
		if dc.top <= line && line <= dc.Last && (in == nil || dc.Last-dc.top <= in.Last-in.top) {
			in = dc
		}
		if near == nil || distance(dc, line) < distance(near, line) {
			near = dc
		}
	}
	switch {
	case near == nil:
		return nil, noDecl(p, read)
	case in == nil:
		return nil, &Refusal{fmt.Sprintf("%s:%d is in no declaration. Nearest: %s:%d %s.", p, line, p, near.First, near.names())}
	}
	return in, nil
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
	switch {
	case d.Kind == "method" && d.Recv != "":
		return "method " + d.Recv + "." + d.Name
	case strings.Contains(d.Name, ", "):
		return cut(d.Kind+" ("+d.Name+")", d.room())
	}
	return d.Kind + " " + d.Name
}

// room is the bytes d's text may hold. A const or var has no body to stop
// at, so its whole text is cut sooner.
func (d *Decl) room() int {
	if d.Kind == "const" || d.Kind == "var" {
		return 80
	}
	return 200
}

// text is d's declaration text at detail det.
func (d *Decl) text(det Detail) string {
	if det == Names {
		return d.names()
	}
	return d.Sig
}

// used is d's use count, with "~" and the uses by name only when there are.
func (d *Decl) used() string {
	if d.UsedByName > 0 {
		return fmt.Sprintf("used %d ~%d", d.Used, d.UsedByName)
	}
	return fmt.Sprintf("used %d", d.Used)
}

// line is d's line in a file outline.
func (d *Decl) line(det Detail) string {
	s := fmt.Sprintf("  %d-%d  %s", d.First, d.Last, d.text(det))
	if d.Kind != "const" && d.Kind != "var" {
		s += "  " + d.used()
	}
	if det == Docs && d.Doc != "" {
		s += "\n      " + d.Doc
	}
	return s
}
