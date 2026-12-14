package gates_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The reproduction pod carries no project cache: its go and npm caches are
// its own emptyDirs, so the code a card's command runs cannot read another
// project's (or its own session's) cached state.
func TestAReproductionPodCarriesNoProjectCache(t *testing.T) {
	r := newRig(t, nil)
	c := g2Pods(t, r)
	g2ReproCard(r, "go test ./...")
	c.script(g2Runs(g2ReproLine(0, "ok")), g2Runs(g2ReproLine(0, "ok")))
	if _, err := g2Reproduction(t, r); err != nil {
		t.Fatal(err)
	}
	pods := c.created()
	if len(pods) != 2 {
		t.Fatalf("pods = %v, want the base's and the head's", pods)
	}
	for _, name := range pods {
		spec, err := json.Marshal(c.podSpec(name))
		if err != nil {
			t.Fatal(err)
		}
		for _, not := range []string{"persistentVolumeClaim", factoryd.CacheClass, "cache-agent-"} {
			if strings.Contains(string(spec), not) {
				t.Fatalf("pod %s names %s:\n%s", name, not, spec)
			}
		}
	}
}
