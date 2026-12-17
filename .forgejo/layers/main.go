// Command layers holds the import rules and the ratchets of the plan that
// cuts internal/factoryd into parts. Run from this directory:
//
//	go run . <repository root> <base ref>
//
// The import rules read the production imports of `go list ./...`:
//
//   - The kernel (internal/kernel, internal/ask) imports no client, no part
//     and not the engine, and internal/kernel does not import internal/ask.
//   - A client (internal/objects, internal/kube, internal/forge,
//     internal/registry) imports no part and not the engine.
//   - Only cmd/factoryd, internal/console and the parts that left the
//     engine (partsOnTop) import the engine (internal/factoryd), and the
//     importers in engineExceptions until the plan removes them.
//   - Nothing under the engine imports a part that left it.
//   - A package under internal/words imports no part and not the engine.
//   - The state machine (internal/taskflow) imports no part and not the
//     engine, and nothing under the engine imports it.
//
// The ratchets compare the tree against its merge base with the base ref:
//
//   - The method counts of Runner, PGStore and fakeStore, and the method
//     count of the interface Store, in internal/factoryd, do not rise.
//   - No new top-level name that starts with Pg and a capital.
//   - A package directory gets no more test files of its own package
//     (internal tests) than it has at the merge base. A new test file
//     declares the package's _test package. A package that did not exist
//     at the base starts with the test files it brings: a file of its name
//     was at the base.
package main

import (
	"archive/tar"
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"slices"
	"strings"
	"unicode"
)

var (
	kernel  = []string{"internal/kernel", "internal/ask"}
	clients = []string{"internal/objects", "internal/kube", "internal/forge", "internal/registry"}
	parts   = []string{"internal/upkeep", "internal/roll", "internal/messenger", "internal/intake", "internal/projects",
		"internal/chain", "internal/agentdoc", "internal/metrics", "internal/freeze"}
	engine        = "internal/factoryd"
	engineImports = []string{"cmd/factoryd", "internal/console"}
	words         = "internal/words"
	taskflow      = "internal/taskflow"
	// partsOnTop left the engine: each imports the engine, and the engine
	// never imports one. A part that leaves joins this list.
	partsOnTop = []string{"internal/freeze", "internal/agentdoc/capture", "internal/upkeep", "internal/projects", "internal/messenger", "internal/digest",
		"internal/monitor", "internal/intake", "internal/chain", "internal/roll"}
	// engineExceptions import the engine today. Each leaves this list when
	// the plan's step that ends it lands.
	engineExceptions = map[string]string{
		"cmd/agent-worker":      "imports internal/worker once the worker code moves there",
		"internal/facefixtures": "imports the parts its fixtures build once they move",
		"internal/factoryd/pg":  "goes at the end of phase 2",
	}
	counted = []string{"Runner", "PGStore", "fakeStore"}
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: go run . <repository root> <base ref>")
		os.Exit(2)
	}
	refusals, err := run(os.Args[1], os.Args[2])
	if err != nil {
		fmt.Fprintln(os.Stderr, "layers:", err)
		os.Exit(2)
	}
	for _, r := range refusals {
		fmt.Println(r)
	}
	if len(refusals) > 0 {
		os.Exit(1)
	}
}

func run(root, base string) ([]string, error) {
	imports, err := goImports(root)
	if err != nil {
		return nil, err
	}
	refusals := importRules(imports)
	mb, err := git(root, "merge-base", base, "HEAD")
	if err != nil {
		return nil, err
	}
	now, err := worktreeFiles(root)
	if err != nil {
		return nil, err
	}
	then, err := baseFiles(root, strings.TrimSpace(string(mb)))
	if err != nil {
		return nil, err
	}
	a, err := measure(then)
	if err != nil {
		return nil, fmt.Errorf("merge base: %w", err)
	}
	b, err := measure(now)
	if err != nil {
		return nil, err
	}
	return append(refusals, ratchets(a, b)...), nil
}

// goImports maps each package of the module, by its path inside the
// module, to the packages of the module it imports in its production code.
func goImports(root string) (map[string][]string, error) {
	cmd := exec.Command("go", "list", "-f", "{{.ImportPath}}{{range .Imports}} {{.}}{{end}}", "./...")
	cmd.Dir = root
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w", err)
	}
	mod := exec.Command("go", "list", "-m")
	mod.Dir = root
	m, err := mod.Output()
	if err != nil {
		return nil, fmt.Errorf("go list -m: %w", err)
	}
	prefix := strings.TrimSpace(string(m)) + "/"
	imports := map[string][]string{}
	for line := range strings.Lines(string(out)) {
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		p := strings.TrimPrefix(f[0], prefix)
		imports[p] = nil
		for _, i := range f[1:] {
			if rel, ok := strings.CutPrefix(i, prefix); ok {
				imports[p] = append(imports[p], rel)
			}
		}
	}
	return imports, nil
}

func under(p string, set ...string) bool {
	for _, s := range set {
		if p == s || strings.HasPrefix(p, s+"/") {
			return true
		}
	}
	return false
}

func importRules(imports map[string][]string) []string {
	var out []string
	for _, p := range slices.Sorted(maps.Keys(imports)) {
		for _, i := range imports[p] {
			switch {
			case under(p, kernel...) && (under(i, clients...) || under(i, parts...) || under(i, engine)):
				out = append(out, fmt.Sprintf("%s imports %s: the kernel imports no client, no part and not the engine. Move the code that needs %s to the part that uses it.", p, i, i))
			case under(p, "internal/kernel") && under(i, "internal/ask"):
				out = append(out, fmt.Sprintf("%s imports %s: the kernel sits below ask. Move the code that needs ask into internal/ask.", p, i))
			case under(p, clients...) && (under(i, parts...) || under(i, engine)):
				out = append(out, fmt.Sprintf("%s imports %s: a client imports no part and not the engine. Move the code that needs %s to the part that uses the client.", p, i, i))
			case under(p, engine) && under(i, partsOnTop...):
				out = append(out, fmt.Sprintf("%s imports %s: the engine imports no part that left it. Hand the engine a function that the program's start fills, or move the name down into the engine.", p, i))
			case under(p, words) && (i == engine || under(i, parts...) || under(i, partsOnTop...)):
				out = append(out, fmt.Sprintf("%s imports %s: a package under internal/words imports no part and not the engine. Move the code that needs %s up to the part that uses it.", p, i, i))
			case p == taskflow && (i == engine || under(i, parts...) || under(i, partsOnTop...)):
				out = append(out, fmt.Sprintf("%s imports %s: the state machine imports no part and not the engine. Move the code that needs %s up to the part that uses it, or the name it needs down into a package both import.", p, i, i))
			case under(p, engine) && i == taskflow:
				out = append(out, fmt.Sprintf("%s imports %s: nothing under the engine imports the state machine. Move the name it needs down into a package both import, or the code that needs it up to the part that uses it.", p, i))
			case i == engine && !under(p, engine) && !slices.Contains(engineImports, p) && !under(p, partsOnTop...) && engineExceptions[p] == "":
				out = append(out, fmt.Sprintf("%s imports %s: only %s and the parts that left it (%s) import the engine. Import the part that holds the name, or move the name down to it.", p, i, strings.Join(engineImports, ", "), strings.Join(partsOnTop, ", ")))
			}
		}
	}
	return out
}

func mapsKeys[K comparable, V any](m map[K]V) []K {
	ks := make([]K, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	return ks
}

// skipped reports whether go list ./... leaves the path out.
func skipped(p string) bool {
	for _, e := range strings.Split(path.Dir(p), "/") {
		if e == "testdata" || e == "vendor" || strings.HasPrefix(e, ".") || strings.HasPrefix(e, "_") {
			return true
		}
	}
	return false
}

func git(root string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// worktreeFiles reads the Go files git tracks or would track, as they are
// in the working tree.
func worktreeFiles(root string) (map[string][]byte, error) {
	out, err := git(root, "ls-files", "-z", "--cached", "--others", "--exclude-standard", "--", "*.go")
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for _, p := range strings.Split(strings.TrimRight(string(out), "\x00"), "\x00") {
		if p == "" || skipped(p) {
			continue
		}
		b, err := os.ReadFile(path.Join(root, p))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		files[p] = b
	}
	return files, nil
}

// baseFiles reads the Go files of commit rev.
func baseFiles(root, rev string) (map[string][]byte, error) {
	out, err := git(root, "archive", "--format=tar", rev)
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	tr := tar.NewReader(bytes.NewReader(out))
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return files, nil
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg || !strings.HasSuffix(h.Name, ".go") || skipped(h.Name) {
			continue
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			return nil, err
		}
		files[h.Name] = b
	}
}

type tree struct {
	methods   map[string]map[string]string // type -> method -> file
	pgNames   map[string]string            // name -> file
	internals map[string][]string          // directory -> internal test files
	pkgs      map[string]bool              // directories that hold a package
	names     map[string]bool              // base names of the Go files
}

func measure(files map[string][]byte) (tree, error) {
	t := tree{methods: map[string]map[string]string{}, pgNames: map[string]string{}, internals: map[string][]string{}, pkgs: map[string]bool{}, names: map[string]bool{}}
	for _, n := range append(slices.Clone(counted), "Store") {
		t.methods[n] = map[string]string{}
	}
	fset := token.NewFileSet()
	for _, p := range slices.Sorted(maps.Keys(files)) {
		test := strings.HasSuffix(p, "_test.go")
		if test {
			f, err := parser.ParseFile(fset, p, files[p], parser.PackageClauseOnly)
			if err != nil {
				return t, err
			}
			if !strings.HasSuffix(f.Name.Name, "_test") {
				t.internals[path.Dir(p)] = append(t.internals[path.Dir(p)], path.Base(p))
			}
		}
		t.names[path.Base(p)] = true
		if !test {
			t.pkgs[path.Dir(p)] = true
		}
		inEngine := path.Dir(p) == engine
		if test && !inEngine {
			continue
		}
		f, err := parser.ParseFile(fset, p, files[p], parser.SkipObjectResolution)
		if err != nil {
			return t, err
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if d.Recv != nil {
					if r := recvName(d.Recv.List[0].Type); inEngine && t.methods[r] != nil && r != "Store" {
						t.methods[r][d.Name.Name] = p
					}
				} else if !test {
					pgName(t, d.Name.Name, p)
				}
			case *ast.GenDecl:
				for _, s := range d.Specs {
					switch s := s.(type) {
					case *ast.TypeSpec:
						if !test {
							pgName(t, s.Name.Name, p)
						}
						if it, ok := s.Type.(*ast.InterfaceType); ok && inEngine && !test && s.Name.Name == "Store" {
							for _, m := range it.Methods.List {
								for _, n := range m.Names {
									t.methods["Store"][n.Name] = p
								}
							}
						}
					case *ast.ValueSpec:
						if !test {
							for _, n := range s.Names {
								pgName(t, n.Name, p)
							}
						}
					}
				}
			}
		}
	}
	return t, nil
}

func pgName(t tree, n, p string) {
	if r := []rune(n); len(r) > 2 && strings.HasPrefix(n, "Pg") && unicode.IsUpper(r[2]) {
		t.pgNames[n] = p
	}
}

func recvName(e ast.Expr) string {
	for {
		switch x := e.(type) {
		case *ast.StarExpr:
			e = x.X
		case *ast.IndexExpr:
			e = x.X
		case *ast.IndexListExpr:
			e = x.X
		case *ast.Ident:
			return x.Name
		default:
			return ""
		}
	}
}

func ratchets(then, now tree) []string {
	var out []string
	for _, n := range append(slices.Clone(counted), "Store") {
		if len(now.methods[n]) <= len(then.methods[n]) {
			continue
		}
		var added []string
		for _, m := range slices.Sorted(maps.Keys(now.methods[n])) {
			if _, ok := then.methods[n][m]; !ok {
				added = append(added, m+" ("+path.Base(now.methods[n][m])+")")
			}
		}
		out = append(out, fmt.Sprintf("%s has %d methods, %d at the merge base. New: %s. A new method goes on the type of its part, the part its file name's prefix names, and the store's SQL goes on that part's store type.",
			n, len(now.methods[n]), len(then.methods[n]), strings.Join(added, ", ")))
	}
	for _, n := range slices.Sorted(maps.Keys(now.pgNames)) {
		if _, ok := then.pgNames[n]; !ok {
			out = append(out, fmt.Sprintf("%s (%s) is a new Pg name: the store's names go to the part that owns the table, and a test of a part's store is that part's test.", n, now.pgNames[n]))
		}
	}
	for _, d := range slices.Sorted(maps.Keys(now.internals)) {
		base := len(then.internals[d])
		if !then.pkgs[d] {
			// a package that did not exist at the base starts with the test files it brings
			base = 0
			for _, n := range now.internals[d] {
				if then.names[n] {
					base++
				}
			}
		}
		if len(now.internals[d]) > base {
			out = append(out, fmt.Sprintf("%s has %d test files of its own package, %d at the merge base: a new test file declares package %s_test and tests exported names.",
				d, len(now.internals[d]), base, path.Base(d)))
		}
	}
	return out
}
