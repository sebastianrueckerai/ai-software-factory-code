package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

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
