package routines_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/agentdoc"
)

var docsBefore = map[string]string{"docs/agents/coding.md": "coding v1\n", "docs/agents/title.md": "title v1\n",
	"docs/agents/old.md": "old\n", "docs/card-flow.md": "flow v1\n"}

// the pod's paths are in its clone of the document repository, a sibling of the code's.
var regeneration = agentdoc.Result{Files: map[string]string{
	"../design/docs/agents/coding.md":       "coding v2\n",
	"../design/docs/agents/raw/coding.json": "{}\n",
	"../design/docs/agents/title.md":        "title v1\n",
	"../design/docs/card-flow.md":           "flow v2\n",
}, Gone: []string{"../design/docs/agents/old.md"}}

// A regeneration commits onto the document repository's default branch as the docs writer,
// deletes a file the map drops, files no card, and run again commits nothing. Without the docs
// writer's token the pass is refused before any pod.
func TestTheAgentdocPassCommitsTheRegenerationAsTheDocsWriter(t *testing.T) {
	res := regeneration
	a := newAgentdocWorld(t, docsBefore, "docs-tok", func() (string, int32) { return regenerationLog(t, res), 0 })
	ran, err := a.run(codeProject, "agent-map", "run-now", at)
	if err != nil {
		t.Fatal(err)
	}
	if ran.Outcome != "reported" {
		t.Fatalf("result %+v, want reported", ran)
	}
	for path, want := range map[string]string{"docs/agents/coding.md": "coding v2\n", "docs/agents/raw/coding.json": "{}\n", "docs/card-flow.md": "flow v2\n", "docs/agents/title.md": "title v1\n"} {
		if got, _ := a.fj.File(docsRepo, "main", path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	if _, ok := a.fj.File(docsRepo, "main", "docs/agents/old.md"); ok {
		t.Error("the file the map drops is still there")
	}
	head := a.fj.Branch(docsRepo, "main")
	for _, c := range a.fj.Calls() {
		if strings.Contains(c, "/repos/"+docsRepo+"/contents") && !strings.HasSuffix(c, " token docs-tok") {
			t.Errorf("a write to the document repository: %q, want the docs writer's token", c)
		}
	}
	if cards := a.taskRows(); len(cards) != 0 {
		t.Errorf("cards %+v, want none", cards)
	}
	res = agentdoc.Result{}
	ran, err = a.run(codeProject, "agent-map", "run-now", at.Add(time.Hour))
	if err != nil || ran.Outcome != "no change" || a.fj.Branch(docsRepo, "main") != head {
		t.Fatalf("second run %+v %v, head %s -> %s; want no change and no commit", ran, err, head, a.fj.Branch(docsRepo, "main"))
	}

	none := newAgentdocWorld(t, docsBefore, "", func() (string, int32) { return regenerationLog(t, regeneration), 0 })
	head = none.fj.Branch(docsRepo, "main")
	if _, err := none.run(codeProject, "agent-map", "run-now", at); err == nil || none.pods != 0 || none.fj.Branch(docsRepo, "main") != head {
		t.Fatalf("a factoryd without the docs writer's token: err %v, %d pods; want refused before any pod, no commit", err, none.pods)
	}
}
