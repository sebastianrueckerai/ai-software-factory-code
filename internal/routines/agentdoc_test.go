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

// A regeneration that moves files commits them onto the document repository's default branch in
// one commit as the docs writer, deletes a file the map drops, and files no card. Run again with
// nothing moved, it commits nothing.
func TestTheAgentdocPassCommitsTheRegenerationAsTheDocsWriter(t *testing.T) {
	res := regeneration
	a := newAgentdocWorld(t, docsBefore, "docs-tok", func() (string, int32) { return regenerationLog(t, res), 0 })
	ran, err := a.run(codeProject, "agent-map", "run-now", at)
	if err != nil {
		t.Fatal(err)
	}
	if ran.Outcome != "reported" || !strings.HasPrefix(ran.Note, "regenerated 4 files, commit ") {
		t.Fatalf("result %+v, want reported with four files", ran)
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
	if msg := a.fj.Message(docsRepo, head); !strings.Contains(msg, "regenerate at code c0dec0d") || !strings.Contains(msg, "Factory-Role: routine") {
		t.Errorf("commit message %q", msg)
	}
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
}

// A regeneration the document repository holds already, a human's commit having landed it,
// commits nothing and ends the run "no change".
func TestTheAgentdocPassCommitsNothingTheRepositoryHolds(t *testing.T) {
	held := agentdoc.Result{Files: map[string]string{"../design/docs/agents/title.md": "title v1\n"}}
	a := newAgentdocWorld(t, docsBefore, "docs-tok", func() (string, int32) { return regenerationLog(t, held), 0 })
	head := a.fj.Branch(docsRepo, "main")
	res, err := a.run(codeProject, "agent-map", "run-now", at)
	if err != nil || res.Outcome != "no change" || a.fj.Branch(docsRepo, "main") != head {
		t.Fatalf("result %+v %v; want no change and no commit", res, err)
	}
}

// A pod that fails commits nothing and fails the run. A factoryd without the docs writer's token
// and a project with no document repository are refused before any pod runs.
func TestTheAgentdocPassFailsLoud(t *testing.T) {
	for name, tc := range map[string]struct {
		docs  map[string]string
		token string
		exit  int32
		pod   bool
	}{
		"a pod that fails":       {docsBefore, "docs-tok", 1, true},
		"no docs writer":         {docsBefore, "", 0, false},
		"no document repository": {nil, "docs-tok", 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			a := newAgentdocWorld(t, tc.docs, tc.token, func() (string, int32) { return "agentdoc: boom\n", tc.exit })
			head := ""
			if tc.docs != nil {
				head = a.fj.Branch(docsRepo, "main")
			}
			_, err := a.run(codeProject, "agent-map", "run-now", at)
			if err == nil {
				t.Fatal("the run succeeded, want it failed")
			}
			if (a.pods > 0) != tc.pod {
				t.Errorf("pods = %d, want a pod: %v", a.pods, tc.pod)
			}
			if tc.docs != nil && a.fj.Branch(docsRepo, "main") != head {
				t.Error("a failed run committed")
			}
		})
	}
}
