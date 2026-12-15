package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// writeFixtureModule writes the smallest module the resolver and the page
// renderer can point provenance at, and loads its symbol table.
func writeFixtureModule(t *testing.T) (string, *symbolTable) {
	t.Helper()
	root := t.TempDir()
	src := filepath.Join(root, "internal", "fixture")
	if err := os.MkdirAll(src, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a.go"), []byte(`package fixture

// Foo does.
func Foo() {}

// R is a receiver.
type R struct{}

// M is a method.
func (r *R) M() {}

// offered offers.
func (r *R) offered() {}

const Bar = "bar"

const askConst = "ask"

// buildOpencodeConfig builds.
func buildOpencodeConfig() {}

// S holds a field.
type S struct {
	Field string
}
`), 0o640); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(root, "internal", "other")
	if err := os.MkdirAll(other, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(other, "b.go"), []byte(`package other

// Guide is in another package.
const Guide = "guide"
`), 0o640); err != nil {
		t.Fatal(err)
	}
	syms, err := loadSymbols(root)
	if err != nil {
		t.Fatal(err)
	}
	return root, syms
}

// A builder's symbol resolves to its file and line, by method, qualified
// name or field. A copy in a sibling worktree never wins a permalink, and a
// bare name two other packages declare is rot, not the first hit.
func TestLoadSymbolsResolvesTheBuilders(t *testing.T) {
	root, _ := writeFixtureModule(t)
	for file, src := range map[string]string{
		filepath.Join(root, ".worktrees", "closeout", "internal", "fixture", "a.go"): "package fixture\n\n// Foo is a worktree copy.\nfunc Foo() {}\n",
		filepath.Join(root, "internal", "third", "c.go"):                             "package third\n\n// Guide is a second bare Guide.\nconst Guide = \"guide3\"\n",
	} {
		if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(src), 0o640); err != nil {
			t.Fatal(err)
		}
	}
	syms, err := loadSymbols(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ dir, symbol, want string }{
		{"internal/fixture", "(*R).M", "internal/fixture/a.go:10"},
		{"internal/fixture", "(R).M", "internal/fixture/a.go:10"},
		{"internal/fixture", "fixture.Bar+scrubbed", "internal/fixture/a.go:15"},
		{"internal/fixture", "other.Guide", "internal/other/b.go:4"},
		{"internal/fixture", "fixture.S.Field", "internal/fixture/a.go:24"},
		{"internal/gateway", "Foo", "internal/fixture/a.go:4"},
		{"internal/other", "Guide", "internal/other/b.go:4"},
		{"internal/fixture", "Guide", ""},
		{"internal/fixture", "Nope", ""},
	} {
		rel, line, ok := syms.locate(tc.dir, tc.symbol)
		got := ""
		if ok {
			got = rel + ":" + strconv.Itoa(line)
		}
		if got != tc.want {
			t.Errorf("%s from %s resolved to %q, want %q", tc.symbol, tc.dir, got, tc.want)
		}
	}
}
