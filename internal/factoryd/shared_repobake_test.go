package factoryd

import (
	"path/filepath"
	"testing"
)

// repoBake is the opencode config directory the sandbox image bakes,
// from the repository's files and OPENCODE_BAKE's installed packages.
func repoBake(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "opencode")
	if err := AgentDocBake(filepath.Join("..", ".."), dir); err != nil {
		t.Fatal(err)
	}
	return dir
}
