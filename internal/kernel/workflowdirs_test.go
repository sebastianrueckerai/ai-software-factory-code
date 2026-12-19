package kernel_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// The rule program below .forgejo is no workflow path. Every other path
// below a workflow directory is one, in any case of the directory's name.
func TestTheRuleProgramIsNoWorkflowPath(t *testing.T) {
	for p, want := range map[string]string{
		".forgejo/workflows/pr.yml": ".forgejo",
		".forgejo/gosec.sh":         ".forgejo",
		".forgejo":                  ".forgejo",
		".forgejo/layersx/main.go":  ".forgejo",
		".forgejo/LAYERS/main.go":   ".forgejo",
		".FORGEJO/layers/main.go":   ".forgejo",
		".github/layers/main.go":    ".github",
		".forgejo/layers":           "",
		".forgejo/layers/main.go":   "",
		"internal/kernel/task.go":   "",
	} {
		if dir, ok := kernel.WorkflowPath(p); dir != want || ok != (want != "") {
			t.Errorf("WorkflowPath(%s) = %q, %v, want %q", p, dir, ok, want)
		}
	}
}
