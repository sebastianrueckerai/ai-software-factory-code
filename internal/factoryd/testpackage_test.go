package factoryd

import (
	"go/parser"
	"go/token"
	"path/filepath"
	"testing"
)

// Every test file of the package is of package factoryd. One file of
// package factoryd_test makes go vet compile the package with all its tests
// as one unit, near 4 GB in one process, where it otherwise type-checks
// them in about 1 GB.
func TestNoExternalTestPackage(t *testing.T) {
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		f, err := parser.ParseFile(token.NewFileSet(), name, nil, parser.PackageClauseOnly)
		if err != nil {
			t.Fatal(err)
		}
		if f.Name.Name != "factoryd" {
			t.Errorf("%s is of package %s: write it in package factoryd, or in internal/facefixtures when it imports a package that imports factoryd", name, f.Name.Name)
		}
	}
}
