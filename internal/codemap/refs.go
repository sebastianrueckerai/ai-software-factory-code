package codemap

import (
	"context"
	"path"
	"slices"
	"strings"
	"sync/atomic"

	ts "github.com/tree-sitter/go-tree-sitter"
)

// Ref is one reference from the body or signature of From to To.
type Ref struct {
	From, To *Decl
	Line     int  // the line of the reference
	ByName   bool // matched by rule 4 of spec 5.4
}

// Refs is every reference between declarations of the tree, test files
// included.
func (x *Index) Refs() []Ref { return x.refs }

// ref is a call or type name as the query found it.
type ref struct {
	from       *Decl // the innermost declaration that holds it
	name, qual string
	line       int
	at         uint
}

// imp is one name an import binds in a file.
type imp struct {
	spec string // the Go import path, the JavaScript source or the Python module
	as   string // the name the file uses: a qualifier, or a name imported by name
	name string // the imported name when imported by name, else ""
	to   string // the import in the tree as a lookup scope, or "" outside the tree
	dir  string // the imported directory in the tree, or ""
}

// imports is what the import whose path or module is n binds.
func imports(n *ts.Node, src []byte) []imp {
	text := func(n *ts.Node) string {
		if n == nil {
			return ""
		}
		return n.Utf8Text(src)
	}
	spec := text(n)
	st := n.Parent()
	var out []imp
	switch {
	case st == nil:
	case st.Kind() == "import_spec":
		spec = strings.Trim(spec, `"`)
		as := path.Base(spec)
		if a := st.ChildByFieldName("name"); a != nil {
			as = text(a)
		}
		return []imp{{spec: spec, as: as}}
	case st.Kind() == "string" && st.Parent() != nil:
		for i := range st.Parent().NamedChildCount() {
			c := st.Parent().NamedChild(i)
			if c.Kind() != "import_clause" {
				continue
			}
			for j := range c.NamedChildCount() {
				b := c.NamedChild(j)
				switch b.Kind() {
				case "identifier":
					out = append(out, imp{spec: spec, as: text(b), name: text(b)})
				case "namespace_import":
					out = append(out, imp{spec: spec, as: text(b.NamedChild(0))})
				case "named_imports":
					for k := range b.NamedChildCount() {
						s := b.NamedChild(k)
						if s.Kind() != "import_specifier" {
							continue
						}
						nm := text(s.ChildByFieldName("name"))
						as := nm
						if a := s.ChildByFieldName("alias"); a != nil {
							as = text(a)
						}
						out = append(out, imp{spec: spec, as: as, name: nm})
					}
				}
			}
		}
	case st.Kind() == "import_statement":
		if n.Kind() == "aliased_import" {
			return []imp{{spec: text(n.ChildByFieldName("name")), as: text(n.ChildByFieldName("alias"))}}
		}
		return []imp{{spec: spec, as: spec}}
	case st.Kind() == "import_from_statement":
		for i := range st.ChildCount() {
			if st.FieldNameForChild(uint32(i)) != "name" {
				continue
			}
			c := st.Child(i)
			nm, as := text(c), text(c)
			if c.Kind() == "aliased_import" {
				nm, as = text(c.ChildByFieldName("name")), text(c.ChildByFieldName("alias"))
			}
			out = append(out, imp{spec: spec, as: as, name: nm})
		}
	}
	if len(out) == 0 {
		out = []imp{{spec: spec}}
	}
	return out
}

// link resolves the imports and references of every file by the rules of
// spec 5.4 and counts the uses, until ctx ends.
func (x *Index) link(ctx context.Context) {
	type key struct{ scope, name string } // scope: a file, a directory with "/", or "" for the tree
	decls := map[key][]*Decl{}
	dirs := map[string]bool{}
	for _, p := range x.paths {
		f := x.files[p]
		if f.lang == nil {
			continue
		}
		dirs[path.Dir(p)] = true
		for _, d := range f.decls {
			if d.Kind != "const" && d.Kind != "var" {
				for _, s := range []string{p, path.Dir(p) + "/", ""} {
					decls[key{s, d.Name}] = append(decls[key{s, d.Name}], d)
				}
			}
		}
	}
	// find is the first function or type named name in scope, or with typ
	// the first method of typ. Code outside tests sees no test file.
	find := func(scope, name, typ string, test bool) *Decl {
		for _, d := range decls[key{scope, name}] {
			if (d.Kind == "method") == (typ != "") && d.Recv == typ && (test || !d.Test) {
				return d
			}
		}
		return nil
	}

	mods := map[string]string{}
	for _, p := range x.paths {
		f := x.files[p]
		mod := ""
		if len(f.imports) > 0 && f.lang.name == "Go" {
			mod = x.modDir(path.Dir(p), mods)
		}
		for i := range f.imports {
			x.target(p, mod, &f.imports[i], dirs)
		}
	}

	resolve := func(f *file, scopes []string, r ref) (*Decl, bool) {
		if r.qual != "" {
			typ, self := r.from.Recv, f.lang.self
			if r.from.Kind == "type" {
				typ = r.from.Name
			}
			if self == nil {
				self = []string{r.from.self}
			}
			if typ != "" && slices.Contains(self, r.qual) {
				for _, s := range scopes {
					if d := find(s, r.name, typ, r.from.Test); d != nil {
						return d, false
					}
				}
			}
		}
		root, _, _ := strings.Cut(r.qual, ".")
		for _, m := range f.imports {
			// Python's import a.b binds a
			mroot, _, _ := strings.Cut(m.as, ".")
			switch {
			case r.qual == "" && m.name != "" && m.as == r.name:
				if m.to == "" {
					return nil, false
				}
				return find(m.to, m.name, "", r.from.Test), false
			case r.qual != "" && m.name == "" && m.as == r.qual:
				if m.to == "" {
					return nil, false
				}
				return find(m.to, r.name, "", r.from.Test), false
			case r.qual != "" && mroot == root && m.to == "":
				return nil, false
			}
		}
		if r.qual == "" {
			for _, s := range scopes {
				if d := find(s, r.name, "", r.from.Test); d != nil {
					return d, false
				}
			}
			return nil, false
		}
		// A qualifier that is no import is a value, so the one declaration
		// with the name must be a method.
		var only *Decl
		for _, d := range decls[key{"", r.name}] {
			if r.from.Test || !d.Test {
				if only != nil {
					return nil, false
				}
				only = d
			}
		}
		if only != nil && only.Kind == "method" {
			return only, true
		}
		return nil, false
	}

	type edge struct {
		from, to *Decl
		line     int
	}
	seen, users := map[edge]bool{}, map[edge]bool{}
	for _, p := range x.paths {
		f := x.files[p]
		if f.lang == nil {
			continue
		}
		scopes := []string{p}
		if f.lang.dirScope {
			scopes = append(scopes, path.Dir(p)+"/")
		}
		for i, r := range f.refs {
			if i%1024 == 0 && ctx.Err() != nil {
				return
			}
			to, byName := resolve(f, scopes, r)
			e := edge{r.from, to, r.line}
			// A method's own type is no reference.
			if to == nil || to == r.from || seen[e] ||
				r.from.Kind == "method" && to.Kind == "type" && to.Name == r.from.Recv && path.Dir(to.Path) == path.Dir(r.from.Path) {
				continue
			}
			seen[e] = true
			x.refs = append(x.refs, Ref{r.from, to, r.line, byName})
			if u := (edge{r.from, to, 0}); !r.from.Test {
				users[u] = users[u] || !byName
			}
		}
		f.refs = nil
	}
	for u, exact := range users {
		if exact {
			u.to.Used++
		} else {
			u.to.UsedByName++
		}
	}
}

// target sets where the import m of the file at p points in the tree. dirs
// holds the directories with supported files, and mod is modDir of a Go
// file's directory.
func (x *Index) target(p, mod string, m *imp, dirs map[string]bool) {
	switch x.files[p].lang.name {
	case "Go":
		if d, ok := x.goDir(mod, m.spec); ok && dirs[d] {
			m.to, m.dir = d+"/", d
		}
	case "Python":
		// from a import b: b is a module when a file holds it
		if m.name != "" {
			mod := m.spec + "." + m.name
			if strings.HasSuffix(m.spec, ".") {
				mod = m.spec + m.name
			}
			if t := x.pyFile(p, mod); t != "" {
				m.to, m.dir, m.name = t, path.Dir(t), ""
				return
			}
		}
		if t := x.pyFile(p, m.spec); t != "" {
			m.to, m.dir = t, path.Dir(t)
		}
	default:
		if t := x.jsFile(p, m.spec); t != "" {
			m.to, m.dir = t, path.Dir(t)
		}
	}
}

// modPath is the module path a go.mod declares, or "".
func modPath(src []byte) string {
	for line := range strings.Lines(string(src)) {
		if w := strings.Fields(line); len(w) >= 2 && w[0] == "module" {
			return strings.Trim(w[1], `"`)
		}
	}
	return ""
}

// modDir is the directory of the nearest go.mod at or above dir, or ""
// for none; seen holds the answers so far by directory.
func (x *Index) modDir(dir string, seen map[string]string) string {
	if d, ok := seen[dir]; ok {
		return d
	}
	modSteps.Add(1)
	d := ""
	if _, ok := x.mods[dir]; ok {
		d = dir
	} else if dir != "." {
		d = x.modDir(path.Dir(dir), seen)
	}
	seen[dir] = d
	return d
}

// modSteps counts the directories modDir looks up, which a test holds to
// one a directory.
var modSteps atomic.Int64

// goDir is the directory of the Go import path ip, by the module of the
// go.mod in the directory mod.
func (x *Index) goDir(mod, ip string) (string, bool) {
	if mod == "" {
		return "", false
	}
	if ip == x.mods[mod] {
		return mod, true
	}
	if rest, ok := strings.CutPrefix(ip, x.mods[mod]+"/"); ok {
		return path.Join(mod, rest), true
	}
	return "", false
}

// pyFile is the file of the Python module mod imported by the file at p:
// relative to p with leading dots, else from the root of the tree.
func (x *Index) pyFile(p, mod string) string {
	rest := strings.TrimLeft(mod, ".")
	d := "."
	if dots := len(mod) - len(rest); dots > 0 {
		d = path.Dir(p)
		for range dots - 1 {
			d = path.Dir(d)
		}
	}
	b := path.Join(d, strings.ReplaceAll(rest, ".", "/"))
	cands := []string{path.Join(b, "__init__.py")}
	if rest != "" {
		cands = []string{b + ".py", cands[0]}
	}
	for _, c := range cands {
		if f := x.files[c]; f != nil && f.lang != nil {
			return c
		}
	}
	return ""
}

// jsFile is the file a relative JavaScript or TypeScript import src names:
// as written, with a row's ending in place of a JavaScript one or added, or
// its index file. The importing file's own row is tried first.
func (x *Index) jsFile(p, src string) string {
	if !strings.HasPrefix(src, "./") && !strings.HasPrefix(src, "../") {
		return ""
	}
	b := path.Join(path.Dir(p), src)
	if f := x.files[b]; f != nil && f.lang != nil {
		return b
	}
	idxs := []string{"", "/index"}
	// TypeScript code imports util.ts as ./util.js
	if e := path.Ext(b); e == ".js" || e == ".mjs" || e == ".cjs" || e == ".jsx" {
		b, idxs = strings.TrimSuffix(b, e), []string{""}
	}
	for _, idx := range idxs {
		for _, l := range append([]*lang{langOf(p)}, langs...) {
			for _, e := range l.exts {
				if f := x.files[b+idx+e]; f != nil && f.lang != nil {
					return b + idx + e
				}
			}
		}
	}
	return ""
}
