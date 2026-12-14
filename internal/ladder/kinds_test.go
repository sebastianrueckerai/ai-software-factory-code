package ladder_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// pkgConst is one constant of the factoryd package: its name, the named
// types of its const block, and its string value when it holds one.
type pkgConst struct {
	name       string
	blockTypes []string
	value      string
}

// pkgConsts walks the factoryd package's non-test sources for the string
// constants a kind list must hold.
func pkgConsts(t *testing.T) []pkgConst {
	t.Helper()
	fset := token.NewFileSet()
	var out []pkgConst
	for _, dir := range []string{filepath.Join("..", "factoryd"), filepath.Join("..", "policy"), filepath.Join("..", "kernel")} {
		paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, fileConsts(t, fset, paths)...)
	}
	return out
}

// fileConsts walks the files' const declarations.
func fileConsts(t *testing.T, fset *token.FileSet, paths []string) []pkgConst {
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
					c := pkgConst{name: name.Name, blockTypes: types}
					if i < len(vs.Values) {
						if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							v, err := strconv.Unquote(lit.Value)
							if err == nil {
								c.value = v
							}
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
	if !strings.HasPrefix(name, prefix) || len(name) <= len(prefix) {
		return false
	}
	c := name[len(prefix)]
	return c >= 'A' && c <= 'Z'
}

// sameSet fails unless list holds every value of want once and nothing
// else.
func sameSet(t *testing.T, group string, want, list []string) {
	t.Helper()
	missing, extra := []string{}, []string{}
	for _, w := range want {
		if !slices.Contains(list, w) {
			missing = append(missing, w)
		}
	}
	for _, l := range list {
		if !slices.Contains(want, l) {
			extra = append(extra, l)
		}
	}
	if len(missing) != 0 || len(extra) != 0 {
		t.Fatalf("%s: missing %v, extra %v", group, missing, extra)
	}
}

// Each kind list holds every constant of its group, and nothing else: a
// kind added without its list entry fails the build's tests.
func TestTheKindListsHoldEveryConstant(t *testing.T) {
	consts := pkgConsts(t)
	cases := make([]string, 0, len(factoryd.CaseKinds()))
	for _, k := range factoryd.CaseKinds() {
		cases = append(cases, string(k))
	}
	sameSet(t, "case kinds", values(consts, func(c pkgConst) bool { return slices.Contains(c.blockTypes, "CaseKind") }), cases)
	sameSet(t, "card sources", values(consts, func(c pkgConst) bool { return grouped(c.name, "Source") && c.name != "SourceSizing" }), factoryd.CardSources())
	sameSet(t, "approval kinds", values(consts, func(c pkgConst) bool { return grouped(c.name, "Approval") }), factoryd.ApprovalKinds())
	sameSet(t, "monitor flags", raisedFlags(t), factoryd.MonitorFlags())
	var actions []string
	for _, a := range factoryd.Actions {
		actions = append(actions, a.Name)
	}
	sameSet(t, "actions", values(consts, func(c pkgConst) bool { return grouped(c.name, "Act") }), actions)
	// route_approval and withdraw are the factory's alone
	var human []string
	for _, a := range factoryd.Actions {
		if a.Name != "route_approval" && a.Name != "withdraw" {
			human = append(human, a.Name)
		}
	}
	if got := factoryd.HumanActions(); !slices.Equal(got, human) {
		t.Fatalf("HumanActions = %v, want every action but route_approval and withdraw, in table order: %v", got, human)
	}
}

// values are the constants' string values that in holds.
func values(consts []pkgConst, in func(pkgConst) bool) []string {
	var out []string
	for _, c := range consts {
		if !in(c) {
			continue
		}
		if c.value == "" {
			continue
		}
		out = append(out, c.value)
	}
	return out
}

// raisedFlags are the flag names digest_carddigest_flags.go raises through
// add, in file order.
func raisedFlags(t *testing.T) []string {
	t.Helper()
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filepath.Join("..", "factoryd", "digest_carddigest_flags.go"), nil, 0)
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

// A chat row whose birth kind is unlisted is refused by every writer, a
// poke's among them, so no event kind reaches the inbox unlisted; every
// listed kind and a row no event wrote are stored.
func TestAChatRowOfAnUnlistedKindIsRefused(t *testing.T) {
	w := newWorld(t)
	ctx := w.t.Context()
	const kind = "card_renamed"
	unlisted := factoryd.ChatMessage{Role: "assistant", Kind: factoryd.MessagePoke, Content: "#21 is renamed.", TaskID: "t-1", BirthKind: kind}
	if _, err := w.pg.AddChatMessage(ctx, demoRepo, "anna", unlisted); err == nil || !strings.Contains(err.Error(), kind) {
		t.Errorf("AddChatMessage of birth kind %s: err %v, want a refusal naming the kind", kind, err)
	}
	if _, err := w.pg.Poke(ctx, 1, demoRepo, []string{"anna"}, []bool{false}, unlisted, factoryd.PokeDelivery{}); err == nil || !strings.Contains(err.Error(), kind) {
		t.Errorf("Poke of birth kind %s: err %v, want a refusal naming the kind", kind, err)
	}
	var stored int
	if err := w.pg.DB().QueryRowContext(ctx, `SELECT count(*) FROM chat_messages`).Scan(&stored); err != nil || stored != 0 {
		t.Fatalf("rows after the refusals = %d (%v), want 0", stored, err)
	}
	for _, k := range append(factoryd.BirthKinds(), "") {
		if _, err := w.pg.AddChatMessage(ctx, demoRepo, "anna", factoryd.ChatMessage{Role: "user", Content: "row of " + k, BirthKind: k}); err != nil {
			t.Errorf("AddChatMessage of birth kind %q: %v", k, err)
		}
	}
}
