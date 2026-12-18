// Command layers holds the import rules and the ratchets of the plan that
// cuts internal/factoryd into parts. Run from this directory:
//
//	go run . <repository root> <base ref>
//
// The lists and names the rules work with are data: the file
// architecture/layers.json of the repository under examination holds
// kernel, clients, parts, engine, engine_imports, words, taskflow,
// parts_on_top and counted. An entry is a string or an object with the
// keys package and why. A missing or malformed file ends the program with
// exit 2.
//
// The file's key off switches rules off: each key is a rule's name or all,
// each value the plan roots' task ids that hold it off. A rule is off while
// its list is not empty, and every rule is off while the list of all is
// not. A rule that is off refuses nothing and prints nothing. The rule
// rule/exact-model-name is never off: the key off holds only structure rules.
//
// The import rules read the production imports of `go list ./...`:
//
//   - The kernel imports no client, no part and not the engine, and
//     internal/kernel does not import internal/ask.
//   - A client imports no part and not the engine.
//   - Only the packages of engine_imports and the parts that left the
//     engine (parts_on_top) import the engine.
//   - Nothing under the engine imports a part that left it.
//   - A package under words imports no part and not the engine.
//   - The state machine (taskflow) imports no part and not the engine, and
//     nothing under the engine imports it.
//
// The records of architecture/decisions have numbers from 0001 without a
// gap, and no number twice (structure/decision-numbers).
//
// The rule rule/exact-model-name reads the string literals of every tracked
// Go file that is no test, not under testdata and not under a folder that
// starts with a dot. A literal that holds an exact model name of a large
// provider (exactModel) breaks it: code names a model class, and only the
// gateway's model map names the model behind it.
//
// The ratchets compare the tree against its merge base with the base ref:
//
//   - The method counts of the types of counted (Runner and PGStore), and the
//     method count of the interface Store, in the engine, do not rise.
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
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// rules are the lists and names the import rules and the ratchets work with.
type rules struct {
	kernel, clients, parts []string
	engine                 string
	engineImports          []string
	words, taskflow        string
	partsOnTop, counted    []string
	off                    map[string][]string
}

// layersFile is where a repository keeps its rules as data.
const layersFile = "architecture/layers.json"

// entry is a package or a name, as a plain string or as an object that
// also says why it is on the list.
type entry string

func (e *entry) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*e = entry(s)
		return nil
	}
	var o struct {
		Package string `json:"package"`
		Why     string `json:"why"`
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&o); err != nil {
		return fmt.Errorf("want a string or an object with package and why: %w", err)
	}
	*e = entry(o.Package)
	return nil
}

// loadRules reads the rules from the file layersFile of the repository at
// root.
func loadRules(root string) (rules, error) {
	b, err := os.ReadFile(path.Join(root, layersFile))
	if err != nil {
		return rules{}, fmt.Errorf("%s: %w", layersFile, err)
	}
	var f struct {
		Kernel        []entry             `json:"kernel"`
		Clients       []entry             `json:"clients"`
		Parts         []entry             `json:"parts"`
		Engine        entry               `json:"engine"`
		EngineImports []entry             `json:"engine_imports"`
		Words         entry               `json:"words"`
		Taskflow      entry               `json:"taskflow"`
		PartsOnTop    []entry             `json:"parts_on_top"`
		Counted       []entry             `json:"counted"`
		Off           map[string][]string `json:"off"`
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&f); err != nil {
		return rules{}, fmt.Errorf("%s: %w", layersFile, err)
	}
	names := func(es []entry) []string {
		out := make([]string, len(es))
		for i, e := range es {
			out[i] = string(e)
		}
		return out
	}
	r := rules{kernel: names(f.Kernel), clients: names(f.Clients), parts: names(f.Parts), engine: string(f.Engine), engineImports: names(f.EngineImports),
		words: string(f.Words), taskflow: string(f.Taskflow), partsOnTop: names(f.PartsOnTop), counted: names(f.Counted), off: f.Off}
	for k, v := range map[string][]string{"kernel": r.kernel, "clients": r.clients, "parts": r.parts, "engine": {r.engine}, "engine_imports": r.engineImports,
		"words": {r.words}, "taskflow": {r.taskflow}, "parts_on_top": r.partsOnTop, "counted": r.counted} {
		if len(v) == 0 || slices.Contains(v, "") {
			return rules{}, fmt.Errorf("%s: key %q is missing, empty or holds an empty name", layersFile, k)
		}
	}
	for k := range r.off {
		if k != "all" && !ruleName.MatchString(k) {
			return rules{}, fmt.Errorf("%s: off: %q is no rule name: name a rule as structure/<name>, or all", layersFile, k)
		}
	}
	return r, nil
}

var ruleName = regexp.MustCompile(`^structure/[a-z0-9-]+$`)

// isOff reports whether refusal's rule is off.
func (r rules) isOff(refusal string) bool {
	name, _, _ := strings.Cut(refusal, ":")
	return name != exactModelRule && (len(r.off[name]) > 0 || len(r.off["all"]) > 0)
}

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
	r, err := loadRules(root)
	if err != nil {
		return nil, err
	}
	imports, err := goImports(root)
	if err != nil {
		return nil, err
	}
	refusals := importRules(r, imports)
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
	a, err := measure(r, then)
	if err != nil {
		return nil, fmt.Errorf("merge base: %w", err)
	}
	b, err := measure(r, now)
	if err != nil {
		return nil, err
	}
	numbers, err := decisionNumbers(root)
	if err != nil {
		return nil, err
	}
	models, err := exactModels(now)
	if err != nil {
		return nil, err
	}
	refusals = slices.Concat(refusals, ratchets(r, a, b), numbers, models)
	return slices.DeleteFunc(refusals, r.isOff), nil
}

const exactModelRule = "rule/exact-model-name"

// exactModel matches the exact names of the product lines of the large
// providers, whole words and case-insensitive, up to the end of the name.
// Each family needs the word or number that makes it a model, so "claude-code",
// "claude-1000" and "mistral-key" pass. A new product line is one more
// alternative. "o3" alone is too short to tell from other text and passes. A
// name built by concatenation ("glm-" + "5.4") is not found.
var exactModel = regexp.MustCompile(`(?i)\b(?:glm-\d|gpt-?\d|o\d-(?:mini|preview)|claude-(?:opus|sonnet|haiku|instant|\d{1,2}\b)|(?:sonnet|opus|haiku)-\d|gemini-(?:\d|pro|flash|ultra)|deepseek-(?:chat|coder|reasoner|[vr]\d)|qwen[\d-]|llama-?\d|mistral-(?:large|medium|small|tiny|nemo|\d)|grok-\d|kimi-k\d|minimax-(?:m\d|abab))(?:[\w.-]*\w)?`)

// exactModels are the refusals of the string literals of the non-test Go
// files that name an exact model.
func exactModels(files map[string][]byte) ([]string, error) {
	var out []string
	fset := token.NewFileSet()
	for _, p := range slices.Sorted(maps.Keys(files)) {
		if strings.HasSuffix(p, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, p, files[p], parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			val, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			line := fset.Position(lit.Pos()).Line
			raw := strings.HasPrefix(lit.Value, "`")
			for _, m := range exactModel.FindAllStringIndex(val, -1) {
				at := line
				if raw {
					at += strings.Count(val[:m[0]], "\n")
				}
				out = append(out, fmt.Sprintf("%s: %s:%d names the exact model %q. Code names a model class (small, big, premium, vision). Only the gateway's model map names an exact model.",
					exactModelRule, p, at, val[m[0]:m[1]]))
			}
			return true
		})
	}
	return out, nil
}

// decisionsDir holds the decision records, one file each, named by number.
const decisionsDir = "architecture/decisions"

var decisionFile = regexp.MustCompile(`^(\d{4})-`)

// decisionNumbers are the refusals of the numbers of the decision records:
// one for a number that two records hold, and one for the first gap.
func decisionNumbers(root string) ([]string, error) {
	entries, err := os.ReadDir(path.Join(root, decisionsDir))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	byNumber := map[int][]string{}
	for _, e := range entries {
		m := decisionFile.FindStringSubmatch(e.Name())
		if e.IsDir() || m == nil {
			continue
		}
		n, _ := strconv.Atoi(m[1])
		byNumber[n] = append(byNumber[n], e.Name())
	}
	var out []string
	numbers := slices.Sorted(maps.Keys(byNumber))
	for _, n := range numbers {
		if names := byNumber[n]; len(names) > 1 {
			out = append(out, fmt.Sprintf("structure/decision-numbers: %s holds %d records with the number %04d: %s. Each record has its own number: give the later one the next free number.",
				decisionsDir, len(names), n, strings.Join(names, ", ")))
		}
	}
	for i, n := range numbers {
		if n != i+1 {
			out = append(out, fmt.Sprintf("structure/decision-numbers: %s has no record %04d, and %s follows: the numbers run from 0001 without a gap. Give %s the number %04d.",
				decisionsDir, i+1, byNumber[n][0], byNumber[n][0], i+1))
			break
		}
	}
	return out, nil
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

func importRules(r rules, imports map[string][]string) []string {
	var out []string
	for _, p := range slices.Sorted(maps.Keys(imports)) {
		for _, i := range imports[p] {
			switch {
			case under(p, r.kernel...) && (under(i, r.clients...) || under(i, r.parts...) || under(i, r.engine)):
				out = append(out, fmt.Sprintf("structure/kernel-imports: %s imports %s: the kernel imports no client, no part and not the engine. Move the code that needs %s to the part that uses it.", p, i, i))
			case under(p, "internal/kernel") && under(i, "internal/ask"):
				out = append(out, fmt.Sprintf("structure/kernel-below-ask: %s imports %s: the kernel sits below ask. Move the code that needs ask into internal/ask.", p, i))
			case under(p, r.clients...) && (under(i, r.parts...) || under(i, r.engine)):
				out = append(out, fmt.Sprintf("structure/client-imports: %s imports %s: a client imports no part and not the engine. Move the code that needs %s to the part that uses the client.", p, i, i))
			case under(p, r.engine) && under(i, r.partsOnTop...):
				out = append(out, fmt.Sprintf("structure/engine-imports-part: %s imports %s: the engine imports no part that left it. Hand the engine a function that the program's start fills, or move the name down into the engine.", p, i))
			case under(p, r.words) && (i == r.engine || under(i, r.parts...) || under(i, r.partsOnTop...)):
				out = append(out, fmt.Sprintf("structure/words-imports: %s imports %s: a package under internal/words imports no part and not the engine. Move the code that needs %s up to the part that uses it.", p, i, i))
			case p == r.taskflow && (i == r.engine || under(i, r.parts...) || under(i, r.partsOnTop...)):
				out = append(out, fmt.Sprintf("structure/taskflow-imports: %s imports %s: the state machine imports no part and not the engine. Move the code that needs %s up to the part that uses it, or the name it needs down into a package both import.", p, i, i))
			case under(p, r.engine) && i == r.taskflow:
				out = append(out, fmt.Sprintf("structure/taskflow-importers: %s imports %s: nothing under the engine imports the state machine. Move the name it needs down into a package both import, or the code that needs it up to the part that uses it.", p, i))
			case i == r.engine && !under(p, r.engine) && !slices.Contains(r.engineImports, p) && !under(p, r.partsOnTop...):
				out = append(out, fmt.Sprintf("structure/engine-importers: %s imports %s: only %s and the parts that left it (%s) import the engine. Import the part that holds the name, or move the name down to it.", p, i, strings.Join(r.engineImports, ", "), strings.Join(r.partsOnTop, ", ")))
			}
		}
	}
	return out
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

func measure(r rules, files map[string][]byte) (tree, error) {
	t := tree{methods: map[string]map[string]string{}, pgNames: map[string]string{}, internals: map[string][]string{}, pkgs: map[string]bool{}, names: map[string]bool{}}
	for _, n := range append(slices.Clone(r.counted), "Store") {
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
		inEngine := path.Dir(p) == r.engine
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

func ratchets(r rules, then, now tree) []string {
	var out []string
	for _, n := range append(slices.Clone(r.counted), "Store") {
		if len(now.methods[n]) <= len(then.methods[n]) {
			continue
		}
		var added []string
		for _, m := range slices.Sorted(maps.Keys(now.methods[n])) {
			if _, ok := then.methods[n][m]; !ok {
				added = append(added, m+" ("+path.Base(now.methods[n][m])+")")
			}
		}
		out = append(out, fmt.Sprintf("structure/method-count: %s has %d methods, %d at the merge base. New: %s. A new method goes on the type of its part, the part its file name's prefix names, and the store's SQL goes on that part's store type.",
			n, len(now.methods[n]), len(then.methods[n]), strings.Join(added, ", ")))
	}
	for _, n := range slices.Sorted(maps.Keys(now.pgNames)) {
		if _, ok := then.pgNames[n]; !ok {
			out = append(out, fmt.Sprintf("structure/pg-name: %s (%s) is a new Pg name: the store's names go to the part that owns the table, and a test of a part's store is that part's test.", n, now.pgNames[n]))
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
			out = append(out, fmt.Sprintf("structure/internal-test-files: %s has %d test files of its own package, %d at the merge base: a new test file declares package %s_test and tests exported names.",
				d, len(now.internals[d]), base, path.Base(d)))
		}
	}
	return out
}
