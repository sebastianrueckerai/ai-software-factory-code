package prompts

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// A Prompt comes from Build alone: its fields are unexported, and no code
// writes the literal prompts.Prompt{}, which would make an empty one.
func TestPromptIsClosed(t *testing.T) {
	for _, tree := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(tree, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, path, src, 0)
			if err != nil {
				return err
			}
			ast.Inspect(f, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				if sel, ok := lit.Type.(*ast.SelectorExpr); ok && sel.Sel.Name == "Prompt" {
					if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "prompts" {
						t.Errorf("%s writes a prompts.Prompt literal: only prompts.Build makes a Prompt", fset.Position(lit.Pos()))
					}
				}
				return true
			})
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// A system text reaches a model through three sinks: SystemMessage for the project agent's
// chat, chatPayload for the supervisor model and checkinGateway.Call for a check-in. No other
// function writes a system role.
func TestSystemRoleHasThreeSinks(t *testing.T) {
	got := map[string]bool{}
	for _, tree := range []string{"../../internal", "../../cmd"} {
		err := filepath.WalkDir(tree, func(path string, d fs.DirEntry, err error) error {
			// internal/**/*test fakes an outside system for tests: opencodetest
			// plays opencode, which writes its own system role
			if err == nil && d.IsDir() && tree == "../../internal" && strings.HasSuffix(d.Name(), "test") {
				return filepath.SkipDir
			}
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, path, src, 0)
			if err != nil {
				return err
			}
			for _, decl := range f.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok {
					continue
				}
				ast.Inspect(fn, func(n ast.Node) bool {
					kv, ok := n.(*ast.KeyValueExpr)
					if !ok {
						return true
					}
					v, ok := kv.Value.(*ast.BasicLit)
					if !ok || v.Value != `"system"` {
						return true
					}
					switch k := kv.Key.(type) {
					case *ast.Ident:
						if k.Name != "Role" {
							return true
						}
					case *ast.BasicLit:
						if k.Value != `"role"` {
							return true
						}
					default:
						return true
					}
					name := fn.Name.Name
					if fn.Recv != nil {
						if star, ok := fn.Recv.List[0].Type.(*ast.StarExpr); ok {
							name = star.X.(*ast.Ident).Name + "." + name
						}
					}
					got[filepath.Base(path)+" "+name] = true
					return true
				})
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]bool{"agentdoc_operator.go SystemMessage": true, "session_supervisor.go chatPayload": true, "session_checkin.go checkinGateway.Call": true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("system role written in %v, want only %v", got, want)
	}
}
