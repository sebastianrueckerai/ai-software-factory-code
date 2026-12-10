package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// remove-project takes one name and the dry-run flag (roadmap 272).
func TestParseRemoval(t *testing.T) {
	name, dry, err := parseRemoval([]string{"demo-app"})
	if err != nil || name != "demo-app" || dry {
		t.Fatalf("= %q, %v, %v", name, dry, err)
	}
	name, dry, err = parseRemoval([]string{"--dry-run", "demo-app"})
	if err != nil || name != "demo-app" || !dry {
		t.Fatalf("dry = %q, %v, %v", name, dry, err)
	}
	for _, args := range [][]string{{}, {"--dry-run"}, {"a", "b"}, {"--dry-run", "a", "b"}, {"--dry-run=false", "a", "--extra"}} {
		if _, _, err := parseRemoval(args); err == nil {
			t.Errorf("parseRemoval(%q) accepted", args)
		}
	}
}

// envReadBy is every environment variable fn reads, through the package's
// calls: a function whose first parameter reaches os.Getenv is an env
// reader, and a string literal passed to one is a name.
func envReadBy(t *testing.T, fn string) []string {
	t.Helper()
	fset := token.NewFileSet()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	funcs := map[string]*ast.FuncDecl{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range file.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil {
				funcs[fd.Name.Name] = fd
			}
		}
	}
	callee := func(c *ast.CallExpr) string {
		switch f := c.Fun.(type) {
		case *ast.Ident:
			return f.Name
		case *ast.SelectorExpr:
			if x, ok := f.X.(*ast.Ident); ok && x.Name == "os" {
				return "os." + f.Sel.Name
			}
		}
		return ""
	}
	readers := map[string]bool{"os.Getenv": true, "os.LookupEnv": true}
	for changed := true; changed; {
		changed = false
		for name, fd := range funcs {
			params := fd.Type.Params.List
			if readers[name] || len(params) == 0 || len(params[0].Names) == 0 {
				continue
			}
			first := params[0].Names[0].Name
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok && readers[callee(c)] && len(c.Args) > 0 {
					if id, ok := c.Args[0].(*ast.Ident); ok && id.Name == first {
						readers[name], changed = true, true
					}
				}
				return true
			})
		}
	}
	var names []string
	seen := map[string]bool{}
	var walk func(string)
	walk = func(name string) {
		if seen[name] || funcs[name] == nil {
			return
		}
		seen[name] = true
		ast.Inspect(funcs[name].Body, func(n ast.Node) bool {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if readers[callee(c)] && len(c.Args) > 0 {
				if lit, ok := c.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					v, _ := strconv.Unquote(lit.Value)
					if !slices.Contains(names, v) {
						names = append(names, v)
					}
				}
				return true
			}
			walk(callee(c))
			return true
		})
	}
	walk(fn)
	return names
}

type k8sContainer struct {
	Image   string           `yaml:"image"`
	Command []string         `yaml:"command"`
	Args    []string         `yaml:"args"`
	Env     []map[string]any `yaml:"env"`
}

// container is the first container of the kind/name workload in file.
func container(t *testing.T, file, kind, name string) k8sContainer {
	t.Helper()
	b, err := os.ReadFile(file) // #nosec G304 -- a manifest of this repository
	if err != nil {
		t.Fatal(err)
	}
	dec := yaml.NewDecoder(strings.NewReader(string(b)))
	for {
		var doc struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
			Spec struct {
				Template struct {
					Spec struct {
						Containers []k8sContainer `yaml:"containers"`
					} `yaml:"spec"`
				} `yaml:"template"`
			} `yaml:"spec"`
		}
		if err := dec.Decode(&doc); err != nil {
			t.Fatalf("%s: no %s %s: %v", file, kind, name, err)
		}
		if doc.Kind == kind && doc.Metadata.Name == name {
			return doc.Spec.Template.Spec.Containers[0]
		}
	}
}

// The removal's Job runs the factoryd binary (the image's entrypoint is the
// gateway) with the Deployment's configuration for every variable
// remove-project reads: the same entries, from the same sources, in the
// same order, with the variables their values expand ($(PGUSER)) before
// them. A variable the Deployment leaves unset stays unset, so both take
// the code's default.
func TestRemovalJobRunsWithTheDeploymentsConfiguration(t *testing.T) {
	read := envReadBy(t, "removeProjectMain")
	deploy := container(t, "../../k8s/factoryd.yaml", "Deployment", "factoryd")
	job := container(t, "../../k8s/remove-project.yaml", "Job", "factoryd-remove-project")

	needed := map[string]bool{}
	for _, n := range read {
		needed[n] = true
	}
	ref := regexp.MustCompile(`\$\(([A-Z0-9_]+)\)`)
	for changed := true; changed; {
		changed = false
		for _, e := range deploy.Env {
			v, _ := e["value"].(string)
			if !needed[e["name"].(string)] {
				continue
			}
			for _, m := range ref.FindAllStringSubmatch(v, -1) {
				if !needed[m[1]] {
					needed[m[1]], changed = true, true
				}
			}
		}
	}
	var want []map[string]any
	for _, e := range deploy.Env {
		if needed[e["name"].(string)] {
			want = append(want, e)
		}
	}
	if !reflect.DeepEqual(job.Env, want) {
		t.Errorf("the Job's env:\n%v\nwant the Deployment's entries of %v:\n%v", job.Env, read, want)
	}
	if !slices.Equal(job.Command, deploy.Command) {
		t.Errorf("the Job's command %v, want the Deployment's %v", job.Command, deploy.Command)
	}
	if !slices.Equal(job.Args, []string{"remove-project", "--dry-run", "<name>"}) {
		t.Errorf("the Job's args %v, want the dry run's, the flag before the name", job.Args)
	}
}
