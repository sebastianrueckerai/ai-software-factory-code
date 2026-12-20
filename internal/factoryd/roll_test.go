package factoryd_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// Each target of the roll holds exactly one digest-pinned reference in its
// manifest under k8s/, in the registry main CI pushes to: the roller's
// first read of a target fails on none and on two.
func TestRollTargetsPinOneReferenceEach(t *testing.T) {
	for _, target := range factoryd.RollTargets {
		content, err := os.ReadFile(filepath.Join("..", "..", target.File))
		if err != nil {
			t.Fatal(err)
		}
		ref, _, err := factoryd.PinnedRef(content, target.Image)
		if err != nil {
			t.Errorf("%s: %v", target.File, err)
			continue
		}
		if want := "git.aisoftwarefactory.world/sf/" + target.Image + "@"; !strings.HasPrefix(ref, want) {
			t.Errorf("%s pins %s, want one under %s", target.File, ref, want)
		}
	}
}
