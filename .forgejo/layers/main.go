// Command layers checks the structure rules of a repository: the import
// rules and the ratchets that keep its architecture. Run from this
// directory:
//
//	go run . <repository root> <base ref>
//
// The rules are data: the file architecture/layers.json of the repository
// under examination holds them. Its keys:
//
//   - groups: a group's name to its packages. An entry is a string or an
//     object with the keys package and why. A package is in a group when
//     it is an entry or below one.
//   - rules: a rule's name, structure/<name>, to the rule. An import rule
//     has record (the number of its decision record), says (what it
//     protects), action (what a card that breaks it does), not (groups)
//     and its scope: from (groups, absent for every package of the module)
//     and except (groups). No package of the scope imports a package of
//     not in its production code, as `go list ./...` reads it. A rule that
//     this program carries as code (codeRules) has record alone.
//   - counted: the types whose method counts do not rise.
//   - off: a rule's name or all to the plan roots' task ids that hold it
//     off. A rule is off while its list is not empty, and every rule is off
//     while the list of all is not. A rule that is off refuses nothing.
//
// A fault of the file ends the program with one line and exit 2, also
// while every rule is off. Each rule names a record that
// architecture/decisions holds.
//
// The rules carried as code. The first three compare the tree against its
// merge base with the base ref:
//
//   - structure/method-count: the types of counted and the interface Store,
//     in the packages of the group engine, get no new method.
//   - structure/pg-name: no new top-level name starts with Pg and a capital.
//   - structure/internal-test-files: a package directory gets no more test
//     files of its own package than it has at the merge base. A package
//     that did not exist at the base starts with the test files it brings
//     whose names were at the base.
//   - structure/decision-numbers: the records have numbers from 0001
//     without a gap, and no number twice.
//
// The rule rule/exact-model-name is never off and needs no record. It reads
// the string literals of every tracked Go file that is no test, not under
// testdata and not under a folder that starts with a dot. A literal that
// holds an exact model name of a large provider (exactModel) breaks it.
//
// Each rule that something breaks prints one line, `<rule>: <says>
// (decision NNNN). <action>`, and then one line for each place, indented
// by two spaces. The rules come in the order of their names. The line of
// rule/exact-model-name names no decision.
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

// layersFile is where a repository keeps its rules.
const layersFile = "architecture/layers.json"

// decisionsDir holds the decision records, one file each, named by number.
const decisionsDir = "architecture/decisions"

// rule is one rule of the file. An import rule has every field but from
// and except, which may be absent. A rule carried as code has record alone.
type rule struct {
	Record int      `json:"record"`
	Says   string   `json:"says"`
	Action string   `json:"action"`
	From   []string `json:"from"`
	Except []string `json:"except"`
	Not    []string `json:"not"`
}

// The rules this program carries as code, and their sentences.
const (
	methodCount       = "structure/method-count"
	pgNameRule        = "structure/pg-name"
	internalTestFiles = "structure/internal-test-files"
	decisionNumbers   = "structure/decision-numbers"
	exactModelRule    = "rule/exact-model-name"
)

var codeRules = map[string]struct{ says, action string }{
	methodCount: {"the engine's shared types and its interface Store get no new method",
		"A new method goes on the type of its part, the part its file name's prefix names, and the store's SQL goes on that part's store type."},
	pgNameRule: {"no new top-level name starts with Pg and a capital",
		"The store's names go to the part that owns the table, and a test of a part's store is that part's test."},
	internalTestFiles: {"a package has no more test files of its own package than at the merge base",
		"A new test file declares the package name with the suffix _test and tests exported names."},
	decisionNumbers: {"the decision records have numbers from 0001 without a gap, and no number twice",
		"Give the later of two records with one number the next free number, and close a gap by renumbering the record after it."},
}

const exactModelHead = exactModelRule + ": only the gateway's model map names an exact model. Code names a model class: small, big, premium or vision."

// engineGroup is the group whose packages hold the types of counted.
const engineGroup = "engine"

type rules struct {
	groups  map[string][]string
	rules   map[string]rule
	counted []string
	off     map[string][]string
	records map[int][]string // number -> file names
}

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

func names(es []entry) []string {
	out := make([]string, len(es))
	for i, e := range es {
		out[i] = string(e)
	}
	return out
}

var ruleName = regexp.MustCompile(`^structure/[a-z0-9-]+$`)

// loadRules reads and checks the file layersFile of the repository at
// root.
func loadRules(root string) (rules, error) {
	b, err := os.ReadFile(path.Join(root, layersFile))
	if err != nil {
		return rules{}, fmt.Errorf("%s: %w", layersFile, err)
	}
	var f struct {
		Groups  map[string][]entry  `json:"groups"`
		Rules   map[string]rule     `json:"rules"`
		Counted []entry             `json:"counted"`
		Off     map[string][]string `json:"off"`
	}
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(&f); err != nil {
		return rules{}, fmt.Errorf("%s: %w", layersFile, err)
	}
	records, err := readRecords(root)
	if err != nil {
		return rules{}, err
	}
	r := rules{groups: map[string][]string{}, rules: f.Rules, counted: names(f.Counted), off: f.Off, records: records}
	for g, es := range f.Groups {
		r.groups[g] = names(es)
	}
	if err := r.check(); err != nil {
		return rules{}, fmt.Errorf("%s: %w", layersFile, err)
	}
	return r, nil
}

func (r rules) check() error {
	for _, g := range slices.Sorted(maps.Keys(r.groups)) {
		if len(r.groups[g]) == 0 || slices.Contains(r.groups[g], "") {
			return fmt.Errorf("the group %s is empty or holds an empty name. Give it one package at least, or remove it.", g)
		}
	}
	if len(r.counted) == 0 || slices.Contains(r.counted, "") {
		return fmt.Errorf("key %q is missing, empty or holds an empty name", "counted")
	}
	for _, name := range slices.Sorted(maps.Keys(r.rules)) {
		if err := r.checkRule(name); err != nil {
			return err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(codeRules)) {
		if _, ok := r.rules[name]; !ok {
			return fmt.Errorf("rules has no rule %s, which the program carries as code. Add it with record, the number of the record that holds its reason.", name)
		}
	}
	if _, ok := r.groups[engineGroup]; !ok {
		return fmt.Errorf("groups has no group %s, which %s reads: the packages where the types of counted sit. Add it.", engineGroup, methodCount)
	}
	for _, k := range slices.Sorted(maps.Keys(r.off)) {
		if _, ok := r.rules[k]; !ok && k != "all" {
			return fmt.Errorf("off: %q is no rule of rules. Name a rule that rules holds, or all.", k)
		}
	}
	return nil
}

func (r rules) checkRule(name string) error {
	ru := r.rules[name]
	_, code := codeRules[name]
	recordOnly := ru.Says == "" && ru.Action == "" && len(ru.From)+len(ru.Except)+len(ru.Not) == 0
	switch {
	case !ruleName.MatchString(name):
		return fmt.Errorf("rules: %q is no rule name. Name a rule as structure/ and lower-case letters, digits and hyphens.", name)
	case ru.Record == 0:
		return fmt.Errorf("the rule %s names no decision record. Give it record, the number of the record that holds its reason.", name)
	case len(r.records[ru.Record]) == 0:
		return fmt.Errorf("the rule %s names the decision record %04d, and %s has no file with that number. Write the record, or name the record that holds the rule's reason.", name, ru.Record, decisionsDir)
	case code && !recordOnly:
		return fmt.Errorf("the program carries the rule %s as code. Give it record alone.", name)
	case code:
		return nil
	case recordOnly:
		return fmt.Errorf("the rule %s has only record, and the program carries no rule of that name as code. Give it not, says and action, or remove it.", name)
	case len(ru.Not) == 0:
		return fmt.Errorf("the rule %s has no not. Name the groups whose packages its packages may not import.", name)
	case ru.Says == "":
		return fmt.Errorf("the rule %s has no says. Say in one sentence what it protects.", name)
	case ru.Action == "":
		return fmt.Errorf("the rule %s has no action. Say in one sentence what a card that breaks it does.", name)
	case strings.HasSuffix(ru.Says, "."):
		return fmt.Errorf("the rule %s: says ends with a full stop. Remove it: the program writes the decision after it.", name)
	}
	for _, field := range []struct {
		key    string
		groups []string
	}{{"from", ru.From}, {"except", ru.Except}, {"not", ru.Not}} {
		for _, g := range field.groups {
			if _, ok := r.groups[g]; !ok {
				return fmt.Errorf("the rule %s names the group %q in %s, and groups has none of that name. Add the group, or name one of %s.",
					name, g, field.key, strings.Join(slices.Sorted(maps.Keys(r.groups)), ", "))
			}
		}
	}
	return nil
}

// head is the first line of rule's refusal.
func (r rules) head(name string) string {
	if name == exactModelRule {
		return exactModelHead
	}
	ru := r.rules[name]
	if c, ok := codeRules[name]; ok {
		ru.Says, ru.Action = c.says, c.action
	}
	return fmt.Sprintf("%s: %s (decision %04d). %s", name, ru.Says, ru.Record, ru.Action)
}

// members are the packages of groups.
func (r rules) members(groups []string) []string {
	var out []string
	for _, g := range groups {
		out = append(out, r.groups[g]...)
	}
	return out
}

func (r rules) isOff(name string) bool {
	return name != exactModelRule && (len(r.off[name]) > 0 || len(r.off["all"]) > 0)
}

// finding is one place that breaks a rule.
type finding struct{ rule, place string }

// report is one refusal for each rule that is on and that findings break:
// its first line and its places, the rules in the order of their names.
func (r rules) report(findings []finding) []string {
	places := map[string][]string{}
	for _, f := range findings {
		if !r.isOff(f.rule) {
			places[f.rule] = append(places[f.rule], "  "+f.place)
		}
	}
	var out []string
	for _, name := range slices.Sorted(maps.Keys(places)) {
		out = append(out, strings.Join(append([]string{r.head(name)}, places[name]...), "\n"))
	}
	return out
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
	models, err := exactModels(now)
	if err != nil {
		return nil, err
	}
	return r.report(slices.Concat(importFindings(r, imports), ratchets(r, a, b), r.numberFindings(), models)), nil
}

// exactModel matches the exact names of the product lines of the large
// providers, whole words and case-insensitive, up to the end of the name.
// Each family needs the word or number that makes it a model, so "claude-code",
// "claude-1000" and "mistral-key" pass. A new product line is one more
// alternative. "o3" alone is too short to tell from other text and passes. A
// name built by concatenation ("glm-" + "5.4") is not found.
var exactModel = regexp.MustCompile(`(?i)\b(?:glm-\d|gpt-?\d|o\d-(?:mini|preview)|claude-(?:opus|sonnet|haiku|instant|\d{1,2}\b)|(?:sonnet|opus|haiku)-\d|gemini-(?:\d|pro|flash|ultra)|deepseek-(?:chat|coder|reasoner|[vr]\d)|qwen[\d-]|llama-?\d|mistral-(?:large|medium|small|tiny|nemo|\d)|grok-\d|kimi-k\d|minimax-(?:m\d|abab))(?:[\w.-]*\w)?`)

// exactModels are the string literals of the non-test Go files that name
// an exact model.
func exactModels(files map[string][]byte) ([]finding, error) {
	var out []finding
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
				out = append(out, finding{exactModelRule, fmt.Sprintf("%s:%d names %q", p, at, val[m[0]:m[1]])})
			}
			return true
		})
	}
	return out, nil
}

var decisionFile = regexp.MustCompile(`^(\d{4})-`)

// readRecords maps the numbers of the decision records to their files.
func readRecords(root string) (map[int][]string, error) {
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
	return byNumber, nil
}

// numberFindings are the numbers that two records hold, and the first gap.
func (r rules) numberFindings() []finding {
	var out []finding
	numbers := slices.Sorted(maps.Keys(r.records))
	for _, n := range numbers {
		if names := r.records[n]; len(names) > 1 {
			out = append(out, finding{decisionNumbers, fmt.Sprintf("%s share %04d", strings.Join(names, ", "), n)})
		}
	}
	for i, n := range numbers {
		if n != i+1 {
			out = append(out, finding{decisionNumbers, fmt.Sprintf("%s follows a gap at %04d", r.records[n][0], i+1)})
			break
		}
	}
	return out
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

// importFindings are the production imports that break an import rule,
// each under every rule it breaks.
func importFindings(r rules, imports map[string][]string) []finding {
	var out []finding
	pkgs := slices.Sorted(maps.Keys(imports))
	for _, name := range slices.Sorted(maps.Keys(r.rules)) {
		ru := r.rules[name]
		if len(ru.Not) == 0 {
			continue
		}
		from, except, not := r.members(ru.From), r.members(ru.Except), r.members(ru.Not)
		for _, p := range pkgs {
			if len(from) > 0 && !under(p, from...) || under(p, except...) {
				continue
			}
			for _, i := range imports[p] {
				if under(i, not...) {
					out = append(out, finding{name, p + " imports " + i})
				}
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
		inEngine := slices.Contains(r.groups[engineGroup], path.Dir(p))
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

func ratchets(r rules, then, now tree) []finding {
	var out []finding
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
		out = append(out, finding{methodCount, fmt.Sprintf("%s has %d methods, %d at the merge base, new: %s",
			n, len(now.methods[n]), len(then.methods[n]), strings.Join(added, ", "))})
	}
	for _, n := range slices.Sorted(maps.Keys(now.pgNames)) {
		if _, ok := then.pgNames[n]; !ok {
			out = append(out, finding{pgNameRule, n + " in " + now.pgNames[n]})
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
			out = append(out, finding{internalTestFiles, fmt.Sprintf("%s has %d, %d at the merge base", d, len(now.internals[d]), base)})
		}
	}
	return out
}
