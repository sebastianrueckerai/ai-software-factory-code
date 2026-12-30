package bump

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A library is one direct requirement of go.mod: a module path and its
// version.
type library struct{ path, version string }

// family is the libraries that move as one unit: the key familyOf gives
// them, in go.mod's order.
type family struct {
	key  string
	libs []library
}

// familyOf is the family of module path: the modules its upstream
// releases together. OpenTelemetry's (go.opentelemetry.io: otel,
// contrib and proto) are one, since each contrib release requires the otel
// release of its day; a GitHub repository's modules are one; any other
// module is a family alone.
func familyOf(path string) string {
	parts := strings.Split(path, "/")
	switch {
	case parts[0] == "go.opentelemetry.io":
		return parts[0]
	case parts[0] == "github.com" && len(parts) >= 3:
		return strings.Join(parts[:3], "/")
	}
	return path
}

var (
	requireBlock = regexp.MustCompile(`(?ms)^require \($(.*?)^\)`)
	requireLine  = regexp.MustCompile(`(?m)^require (\S+ \S+.*)$`)
)

// requirements are go.mod's required modules in the order of their lines,
// the indirect ones too when indirect.
func requirements(mod string, indirect bool) []library {
	var lines []string
	for _, b := range requireBlock.FindAllStringSubmatch(mod, -1) {
		lines = append(lines, strings.Split(b[1], "\n")...)
	}
	for _, l := range requireLine.FindAllStringSubmatch(mod, -1) {
		lines = append(lines, l[1])
	}
	var out []library
	for _, l := range lines {
		f := strings.Fields(l)
		if len(f) < 2 || strings.HasPrefix(f[0], "//") || !indirect && strings.Contains(l, "// indirect") {
			continue
		}
		out = append(out, library{f[0], f[1]})
	}
	return out
}

// left are the paths of the modules that go.mod was requires, directly or
// not, at a version that go.mod is does not: a move took each one to another
// version or out of the build.
func left(was, is string) []string {
	stay := requirements(is, true)
	var out []string
	for _, l := range requirements(was, true) {
		if !slices.Contains(stay, l) {
			out = append(out, l.path)
		}
	}
	return out
}

// families are go.mod's direct requirements, by family, in the order of
// each family's first line.
func families(mod string) []*family {
	var out []*family
	for _, l := range requirements(mod, false) {
		key := familyOf(l.path)
		i := slices.IndexFunc(out, func(g *family) bool { return g.key == key })
		if i < 0 {
			out = append(out, &family{key: key})
			i = len(out) - 1
		}
		out[i].libs = append(out[i].libs, l)
	}
	return out
}

// goLibraries moves go.mod's direct requirements family by family, each
// library to the newest release of its major at the module proxy, or to the
// version its family's pins name (Known), and has
// go mod tidy (Web.Tidy) write go.sum and what the family's move requires
// after each family. A family moves whole or not at all: a lookup or a
// tidy that fails keeps it and names it, among Kept too. A
// newer major the text names, never takes: a newer major number of the
// same path, and a module path of a newer major (/v2, gopkg.in's .v4).
// moves says which families move, by their keys.
func (p *pass) goLibraries(moves func(string) bool) {
	for _, f := range families(p.files["go.mod"]) {
		if moves(f.key) {
			p.goFamily(f)
		}
	}
}

func (p *pass) goFamily(f *family) {
	mod := p.files["go.mod"]
	var newer, moved, modules, main, after []string
	lists := map[string][]string{}
	for _, l := range f.libs {
		modules = append(modules, l.path)
	}
	stays := func(err error) {
		p.failed("%s: %v", f.key, err)
		p.report.Kept = append(p.report.Kept, Kept{Move: Move{Group: f.key, From: f.libs[0].version, Modules: modules}, Why: err.Error()})
	}
	want, err := p.pinned(f.key, len(f.libs))
	if err != nil {
		stays(err)
		return
	}
	var lead library
	to := ""
	for _, l := range f.libs {
		versions, err := p.w.goVersions(p.ctx, l.path)
		if err == nil && len(versions) == 0 {
			err = fmt.Errorf("the module proxy lists no version of %s", l.path)
		}
		if err != nil {
			stays(err)
			return
		}
		pick, other := Newest(l.version, versions, true)
		if other != "" {
			newer = append(newer, l.path+" "+other)
		}
		lists[l.path] = versions
		if want != nil {
			pin := want[len(main)]
			if err := listed([]string{pin}, map[string][]string{l.path: versions}); err != nil {
				stays(err)
				return
			}
			_, pick, _ = strings.Cut(pin, " ")
			at, _ := parseVersion(l.version, true)
			if to, _ := parseVersion(pick, true); slices.Compare(at.nums, to.nums) > 0 {
				pick = l.version // another family's move brought a newer one
			}
		}
		main, after = append(main, l.path+" "+l.version), append(after, l.path+" "+pick)
		major, err := p.newerMajor(l.path)
		if err != nil {
			stays(err)
			return
		}
		if major != "" {
			newer = append(newer, major)
		}
		if pick == l.version {
			continue
		}
		mod = regexp.MustCompile(`(?m)^(\s*(?:require\s+)?`+regexp.QuoteMeta(l.path)+`\s+)`+regexp.QuoteMeta(l.version)+`\b`).ReplaceAllString(mod, "${1}"+pick)
		moved = append(moved, fmt.Sprintf("%s %s → %s", l.path, l.version, pick))
		if to == "" || len(l.path) < len(lead.path) {
			lead, to = l, pick
		}
	}
	for _, n := range newer {
		p.newerOnce(n)
	}
	if to == "" {
		return
	}
	mod, sum, err := p.w.Tidy(p.ctx, mod)
	if err != nil {
		p.failed("%s %s → %s: %v", f.key, lead.version, to, err)
		p.report.Kept = append(p.report.Kept, Kept{Move: Move{Group: f.key, From: lead.version, To: to, Modules: modules}, Why: err.Error()})
		return
	}
	gone := left(p.files["go.mod"], mod)
	p.files["go.mod"], p.files["go.sum"] = mod, sum
	p.report.Moved = append(p.report.Moved, moved...)
	p.report.Groups = append(p.report.Groups, Move{Group: f.key, From: lead.version, To: to, Modules: gone})
	p.exact(f.key, main, after, func(want []string) error { return listed(want, lists) })
}

var (
	majorSuffix  = regexp.MustCompile(`^(.*)/v(\d+)$`)
	gopkgVersion = regexp.MustCompile(`^(gopkg\.in/.*\.v)(\d+)$`)
)

// newerMajor is the newest release of the newest module path of a newer
// major than path's, as the text names it: "github.com/jackc/pgx/v6
// v6.0.1". "" when no newer major has a release.
func (p *pass) newerMajor(path string) (string, error) {
	base, n := path+"/v", 1
	if m := gopkgVersion.FindStringSubmatch(path); m != nil {
		base, n = m[1], atoi(m[2])
	} else if m := majorSuffix.FindStringSubmatch(path); m != nil {
		base, n = m[1]+"/v", atoi(m[2])
	}
	found := ""
	for next := n + 1; ; next++ {
		candidate := base + strconv.Itoa(next)
		versions, err := p.w.goVersions(p.ctx, candidate)
		if err != nil {
			return "", err
		}
		release := newestRelease(versions)
		if release == "" {
			return found, nil
		}
		found = candidate + " " + release
	}
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

// newestRelease is the newest of versions that is a release (v1.2.3, no
// pre-release and no build), "" for none.
func newestRelease(versions []string) string {
	best, at := "", []int(nil)
	for _, v := range versions {
		pv, ok := parseVersion(v, true)
		if !ok || pv.prefix != "v" || pv.suffix != "" || len(pv.nums) != 3 {
			continue
		}
		if at == nil || slices.Compare(pv.nums, at) > 0 {
			best, at = v, pv.nums
		}
	}
	return best
}
