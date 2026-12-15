package codemap_test

import (
	"os/exec"
	"strings"
	"testing"
)

// Only cmd/codemap links the package and its C: the factory's own binaries
// build with CGO_ENABLED=0.
func TestNoFactoryBinaryImportsCodemap(t *testing.T) {
	list := exec.Command("go", "list", "-deps", "./cmd/factoryd", "./cmd/factory-gateway", "./cmd/agent-worker")
	list.Dir = "../.."
	out, err := list.Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	for dep := range strings.Lines(string(out)) {
		if strings.Contains(dep, "internal/codemap") || strings.Contains(dep, "tree-sitter") {
			t.Errorf("a factory binary imports %s", strings.TrimSpace(dep))
		}
	}
}
