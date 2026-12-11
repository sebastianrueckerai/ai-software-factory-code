package factoryd

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Every routine finds a pass, whatever it files and whatever pass it
// names, and each pass is one part's: the part that runs it lists it, and
// no two parts list one name.
func TestEveryRoutinePassIsOnePartOwn(t *testing.T) {
	r := assemble(&runnerBase{}).routines
	seen := map[passKey]int{}
	for _, m := range []map[passKey]routinePass{r.routinePasses(), r.upkeep.routinePasses()} {
		for k := range m {
			seen[k]++
		}
	}
	for k, n := range seen {
		if n > 1 {
			t.Errorf("the pass %s/%s is listed by %d parts", k.files, k.pass, n)
		}
	}
	passes := []string{"", policy.PassTemplate, policy.PassLongWaits, policy.PassUpdate, policy.PassFollow, policy.PassAgentdoc, policy.PassScan}
	for _, files := range []string{policy.FilesHuman, policy.FilesAgent, policy.FilesPullRequest, policy.FilesReport, "no kind"} {
		for _, pass := range passes {
			if r.passOf(files, pass) == nil {
				t.Errorf("no pass runs a routine that files %s with pass %q", files, pass)
			}
		}
	}
	for _, k := range []passKey{{policy.FilesPullRequest, policy.PassFollow}, {policy.FilesPullRequest, policy.PassUpdate}, {policy.FilesReport, policy.PassScan}} {
		if _, ok := r.upkeep.routinePasses()[k]; !ok {
			t.Errorf("upkeep does not list the pass %s/%s", k.files, k.pass)
		}
		if _, ok := r.routinePasses()[k]; ok {
			t.Errorf("the routines list the pass %s/%s, which upkeep runs", k.files, k.pass)
		}
	}
	for _, k := range []passKey{{policy.FilesPullRequest, ""}, {policy.FilesReport, policy.PassLongWaits}, {policy.FilesReport, policy.PassAgentdoc}} {
		if _, ok := r.routinePasses()[k]; !ok {
			t.Errorf("the routines do not list the pass %s/%s", k.files, k.pass)
		}
	}
}
