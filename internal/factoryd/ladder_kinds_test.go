package factoryd

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"
)

// pkgConst is a package-level constant: its name, its value when it is a
// string literal (ok), the type names its const declaration states for any
// of its specs, and its position.
type pkgConst struct {
	name, value, pos string
	ok               bool
	blockTypes       []string
}

// pkgConsts are the package-level constants of dir's non-test files.
func pkgConsts(t *testing.T, dir string) []pkgConst {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var out []pkgConst
	for _, path := range paths {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			g, ok := d.(*ast.GenDecl)
			if !ok || g.Tok != token.CONST {
				continue
			}
			var types []string
			for _, spec := range g.Specs {
				if id, ok := spec.(*ast.ValueSpec).Type.(*ast.Ident); ok {
					types = append(types, id.Name)
				}
			}
			for _, spec := range g.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					c := pkgConst{name: name.Name, blockTypes: types, pos: fset.Position(name.Pos()).String()}
					if i < len(vs.Values) {
						if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							v, err := strconv.Unquote(lit.Value)
							c.value, c.ok = v, err == nil
						}
					}
					out = append(out, c)
				}
			}
		}
	}
	return out
}

// grouped says whether name is prefix followed by a capital letter, as
// SourcePlan is of Source and SourceX is not of Sour.
func grouped(name, prefix string) bool {
	rest, ok := strings.CutPrefix(name, prefix)
	r, _ := utf8.DecodeRuneInString(rest)
	return ok && unicode.IsUpper(r)
}

// raisedFlags are the flag names digest_carddigest_flags.go's add raises.
func raisedFlags(t *testing.T) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "digest_carddigest_flags.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	ast.Inspect(file, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if id, ok := call.Fun.(*ast.Ident); !ok || id.Name != "add" {
			return true
		}
		lit, ok := call.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			t.Errorf("%s: a flag raised by a name that is no string literal", fset.Position(call.Pos()))
			return true
		}
		name, _ := strconv.Unquote(lit.Value)
		if !slices.Contains(out, name) {
			out = append(out, name)
		}
		return true
	})
	if len(out) == 0 {
		t.Fatal("carddigest_flags.go raises no flag through add: the walk no longer finds its flags")
	}
	return out
}

// sameSet fails unless list holds every value of want once and nothing
// else.
func sameSet(t *testing.T, group string, want, list []string) {
	t.Helper()
	for _, v := range want {
		if !slices.Contains(list, v) {
			t.Errorf("%s: the list lacks %q", group, v)
		}
	}
	for i, v := range list {
		if !slices.Contains(want, v) {
			t.Errorf("%s: the list holds %q, which no constant declares", group, v)
		}
		if slices.Contains(list[:i], v) {
			t.Errorf("%s: the list holds %q twice", group, v)
		}
	}
}

// Each kind list holds every constant of its group, and nothing else: a
// kind added without its list entry fails the build's tests.

// Every case kind has its words, so no face falls back to the kind's
// identifier.
func TestEveryCaseKindHasWords(t *testing.T) {
	for _, k := range CaseKinds() {
		if kindRow(k).Words == "" {
			t.Errorf("case kind %s has no words in the kind table", k)
		}
	}
}

// A chat row whose birth kind BirthKinds lacks is refused by every writer,
// a poke's among them, so no event kind reaches the inbox unlisted; every
// listed kind and a row no event wrote are stored.
