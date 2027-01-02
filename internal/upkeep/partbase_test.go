package upkeep_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
)

// The guard refuses a part that it does not know, so a move of it would never get
// its backup. With INFRA_FACTORY_DIR set to the infra repository's factory/, the
// parts of guard.sh are the base layer's, LiteLLM, which stores data outside of it,
// and base-layer, a change that moves no part.
func TestTheGuardKnowsTheBaseLayer(t *testing.T) {
	dir := os.Getenv("INFRA_FACTORY_DIR")
	if dir == "" {
		t.Skip("INFRA_FACTORY_DIR unset")
	}
	script, err := os.ReadFile(filepath.Join(dir, "../k8s/platform/part-guard/guard.sh")) // #nosec G304 G703 -- the test's own variable
	if err != nil {
		t.Fatal(err)
	}
	_, facts, _ := strings.Cut(string(script), "\nfacts() {\n")
	facts, _, _ = strings.Cut(facts, "\n}\n")
	var knows []string
	for _, m := range regexp.MustCompile(`(?m)^ +([a-z][a-z |-]*)\)`).FindAllStringSubmatch(facts, -1) {
		knows = append(knows, strings.Split(m[1], " | ")...)
	}
	slices.Sort(knows)
	want := append([]string{"base-layer", "litellm"}, upkeep.BaseParts...)
	slices.Sort(want)
	if !slices.Equal(knows, want) {
		t.Fatalf("guard.sh knows the parts %q, want %q", knows, want)
	}
}
