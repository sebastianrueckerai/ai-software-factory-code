package codemap

import (
	"cmp"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/textutil"
)

const byNameNote = "\n~ marks a match by name only."

// use is one line of a uses tree: d refers to or is referred to by its
// parent at line at.
type use struct {
	d      *Decl
	at     int
	byName bool
	kids   []*use
}

// Uses prints the declarations that refer to the one symbol names and those
// it refers to, as trees to depth levels. symbol is path:line or a name:
// Name, Recv.Name, dir.Name or dir.Recv.Name. from pages depth 1.
func (x *Index) Uses(symbol string, depth, from int) (string, error) {
	depth = max(depth, 1)
	switch {
	case depth > 3:
		return "", &Refusal{"depth is 1, 2 or 3."}
	case depth > 1 && from > 1:
		return "", &Refusal{"from pages depth 1. Send depth 1 with from, or uses on a line's path:first."}
	}
	from = max(from, 1)
	root, err := x.symbol(symbol)
	if err != nil {
		return "", err
	}

	to, by := map[*Decl][]Ref{}, map[*Decl][]Ref{}
	for _, r := range x.refs {
		to[r.From] = append(to[r.From], r)
		by[r.To] = append(by[r.To], r)
	}
	// uses is one line for each declaration at the other end of refs, at its
	// first reference, callers outside tests first in path and line order.
	uses := func(refs []Ref, callers bool) []*use {
		var us []*use
		at := map[*Decl]*use{}
		for _, r := range refs {
			d := r.To
			if callers {
				d = r.From
			}
			if u := at[d]; u != nil {
				u.at, u.byName = min(u.at, r.Line), u.byName && r.ByName
				continue
			}
			at[d] = &use{d: d, at: r.Line, byName: r.ByName}
			us = append(us, at[d])
		}
		slices.SortStableFunc(us, func(a, b *use) int {
			if !callers {
				return cmp.Compare(a.at, b.at)
			}
			return cmp.Or(cmp.Compare(btoi(a.d.Test), btoi(b.d.Test)), strings.Compare(a.d.Path, b.d.Path), cmp.Compare(a.at, b.at))
		})
		return us
	}
	callers, callees := uses(by[root], true), uses(to[root], false)
	for _, list := range []struct {
		top     []*use
		callers bool
	}{{callers, true}, {callees, false}} {
		seen := map[*Decl]bool{root: true}
		for _, u := range list.top {
			seen[u.d] = true
		}
		level := list.top
		for range depth - 1 {
			var below []*use
			for _, u := range level {
				if u.byName {
					continue
				}
				refs := to[u.d]
				if list.callers {
					refs = by[u.d]
				}
				for _, k := range uses(refs, list.callers) {
					if !seen[k.d] {
						seen[k.d] = true
						u.kids = append(u.kids, k)
						below = append(below, k)
					}
				}
			}
			level = below
		}
	}

	tests := 0
	for _, u := range callers {
		if u.d.Test {
			tests++
		}
	}
	usedBy := fmt.Sprintf("used by %d", len(callers)-tests)
	if tests > 0 {
		usedBy += ", and " + textutil.Plural(tests, "test", "tests")
	}
	for shown := depth; ; shown-- {
		s, whole, err := usesText(root, callers, callees, usedBy, depth, shown, from)
		if whole || shown == 1 || err != nil {
			return s, err
		}
	}
}

// usesText prints the trees to depth shown with the items from from on, and
// whole when they fit in Limit. Else it pages within Limit.
func usesText(root *Decl, callers, callees []*use, usedBy string, depth, shown, from int) (string, bool, error) {
	type item struct {
		n      int // 0 for a header
		text   string
		byName bool
	}
	var items []item
	n := 0
	var walk func(us []*use, level int)
	walk = func(us []*use, level int) {
		for _, u := range us {
			n++
			s := fmt.Sprintf("%s%d", strings.Repeat("  ", level), n)
			if u.byName {
				s += " ~"
			}
			s += fmt.Sprintf("  %s:%d-%d  %s  at %d", u.d.Path, u.d.First, u.d.Last, u.d.head, u.at)
			if u.d.Test {
				s += "  (test)"
			}
			items = append(items, item{n, s, u.byName})
			if level < shown {
				walk(u.kids, level+1)
			}
		}
	}
	header := func(s string, us []*use) item {
		switch {
		case len(us) == 0 || depth == 1:
		case shown < depth:
			s += fmt.Sprintf(", depth %d did not fit, shown to depth %d", depth, shown)
		default:
			s += fmt.Sprintf(", depth %d", depth)
		}
		return item{text: s + ":"}
	}
	items = append(items, header(usedBy, callers))
	walk(callers, 1)
	usesHead := header(fmt.Sprintf("uses %d", len(callees)), callees)
	items = append(items, usesHead)
	walk(callees, 1)
	if from > 1 && from > n {
		return "", false, pastLast(n, from)
	}

	next := func(i int) string {
		return fmt.Sprintf("\nNext: uses symbol %q, from %d.", fmt.Sprintf("%s:%d", root.Path, root.First), i)
	}
	reserve := len(next(n)) + len(usesHead.text) + 1
	for _, it := range items {
		if it.byName {
			reserve += len(byNameNote)
			break
		}
	}
	text := func(paged bool) string {
		var b strings.Builder
		fmt.Fprintf(&b, "%s\n%s:%d-%d", root.Sig, root.Path, root.First, root.Last)
		marked := false
		for _, it := range items {
			if it.n > 0 && it.n < from {
				continue
			}
			if paged && it.n > 0 && b.Len()+1+len(it.text)+reserve > Limit {
				if marked {
					b.WriteString(byNameNote)
				}
				return b.String() + next(it.n)
			}
			b.WriteString("\n" + it.text)
			marked = marked || it.byName
		}
		if marked {
			b.WriteString(byNameNote)
		}
		return b.String()
	}
	if s := text(false); len(s) <= Limit {
		return s, true, nil
	}
	return text(true), false, nil
}

// symbol is the declaration s names, or the refusal that says why there is
// none or lists the ones to choose from.
func (x *Index) symbol(s string) (*Decl, error) {
	if asked, line := pathLine(s); line > 0 {
		p := path.Clean(asked)
		f := x.files[p]
		switch {
		case !fs.ValidPath(p) || f == nil:
			return nil, &Refusal{x.notInTree(asked, p)}
		case f.lang == nil:
			return nil, &Refusal{fmt.Sprintf("uses reads %s. %s is none of these.", langNames(), p)}
		}
		return f.at(p, line)
	}
	if s == "" {
		return nil, &Refusal{"uses needs a symbol: path:line from an outline, or a name."}
	}
	var forms [4][]*Decl
	for _, p := range x.paths {
		dir := path.Dir(p)
		for _, d := range x.files[p].decls {
			switch s {
			case d.Name:
				forms[0] = append(forms[0], d)
			case d.qual():
				forms[1] = append(forms[1], d)
			case dir + "." + d.Name, path.Base(dir) + "." + d.Name:
				forms[2] = append(forms[2], d)
			case dir + "." + d.qual(), path.Base(dir) + "." + d.qual():
				forms[3] = append(forms[3], d)
			}
		}
	}
	for _, ds := range forms {
		switch {
		case len(ds) == 1:
			return ds[0], nil
		case len(ds) > 1:
			var b strings.Builder
			fmt.Fprintf(&b, "%s named %s:", textutil.Plural(len(ds), "declaration", "declarations"), s)
			for i, d := range ds {
				if i == 20 {
					fmt.Fprintf(&b, "\n  and %d more.", len(ds)-20)
					break
				}
				fmt.Fprintf(&b, "\n  %s:%d  %s", d.Path, d.First, d.Sig)
			}
			return nil, &Refusal{b.String() + "\nsend one of these as symbol."}
		}
	}

	name := s[strings.LastIndexByte(s, '.')+1:]
	best, near := -1, []string(nil)
	for _, p := range x.paths {
		for _, d := range x.files[p].decls {
			label := fmt.Sprintf("%s (%s:%d)", d.qual(), d.Path, d.First)
			switch dd := editDistance(name, d.Name); {
			case best < 0 || dd < best:
				best, near = dd, []string{label}
			case dd == best && len(near) < 3:
				near = append(near, label)
			}
		}
	}
	text := fmt.Sprintf("no declaration named %s.", s)
	if len(near) > 0 {
		text += " Near: " + strings.Join(near, ", ") + "."
	}
	return nil, &Refusal{text}
}

// qual is d's name with its type's for a method: Recv.Name.
func (d *Decl) qual() string {
	if d.Recv != "" {
		return d.Recv + "." + d.Name
	}
	return d.Name
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}
