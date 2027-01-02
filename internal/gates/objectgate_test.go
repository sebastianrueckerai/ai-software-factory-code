package gates_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render/facts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// objectRig is the rig on the repository that describes the cluster. Its
// builder of objects answers found and err, and keeps what it was given.
type objectRig struct {
	*rig
	found         []facts.Fact
	err           error
	before, after map[string]string
}

func newObjectRig(t *testing.T) *objectRig {
	t.Helper()
	o := &objectRig{rig: newRig(t, func(tr *policy.Tree) {
		g1Classes()(tr)
		d := &tr.Document.Risk
		d.Classes = []policy.RiskClass{
			{Name: "forbidden", Outcome: policy.OutcomeForbidden},
			{Name: policy.ClassPolicy, Outcome: policy.OutcomeRequiresApproval, Human: true},
			{Name: "cluster", Outcome: policy.OutcomeRequiresApproval, SecondAudit: true},
			{Name: policy.ClassHigh, Outcome: policy.OutcomeRequiresApproval},
			{Name: policy.ClassNormal, Outcome: policy.OutcomeAuto},
		}
		d.Rules = []policy.RiskRule{{Class: "forbidden", Paths: []string{".forgejo/**"}}}
		d.Objects = &policy.RiskObjects{Repository: repoFull, Root: "clusters/sf", Store: "store.example",
			Rules: []policy.RiskRule{{Class: "forbidden", Paths: []string{".forgejo/**"}}, {Class: policy.ClassHigh, Paths: []string{"k8s/**"}}},
			Human: []string{"a/ConfigMap/m"}, Base: []string{"b/*/*"}, Alerts: []string{"a/ConfigMap/r"}}
	})}
	read := func(dir string) map[string]string {
		out := map[string]string{}
		for _, name := range []string{"k8s/a.yaml", "k8s/b.yaml", "README.md"} {
			if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
				out[name] = string(b)
			}
		}
		return out
	}
	o.cfg.ObjectFacts = func(_ context.Context, risk policy.Risk, before, after string) ([]facts.Fact, error) {
		if risk.Objects == nil || risk.Classify([]string{"k8s/a.yaml"}).Class.Name != policy.ClassHigh {
			t.Errorf("the builder got the risk %+v, want the repository's own", risk)
		}
		o.before, o.after = read(before), read(after)
		return o.found, o.err
	}
	o.build()
	return o
}

func TestWhatTheBuiltObjectsShowRaisesTheClass(t *testing.T) {
	memory := facts.Fact{Type: facts.ChangesImage, Object: "a/Deployment/web", Field: "image", Before: "1", After: "2"}
	for name, c := range map[string]struct {
		found []facts.Fact
		path  string
		class string
	}{
		"no fact":                 {nil, "k8s/a.yaml", policy.ClassHigh},
		"one fact":                {[]facts.Fact{memory}, "k8s/a.yaml", "cluster"},
		"a human's object":        {[]facts.Fact{memory, {Type: facts.ChangesConfig, Object: "a/ConfigMap/m", Human: true}}, "k8s/a.yaml", policy.ClassPolicy},
		"a path of a worse class": {[]facts.Fact{memory}, ".forgejo/x.yml", "forbidden"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newObjectRig(t)
			r.found = c.found
			g1Pull(r.rig, map[string]string{c.path: "a: b\n"})
			g, err := g1Policy(r.rig)
			if err != nil {
				t.Fatal(err)
			}
			if g.Class != c.class || !slices.Equal(g.Facts, c.found) || len(g.Cheats) > 0 {
				t.Fatalf("gate = %+v, want class %s with the facts %v", g, c.class, c.found)
			}
			if stored := g1StoredRisk(t, r.rig); stored != c.class {
				t.Errorf("the card's class is %q, want %q", stored, c.class)
			}
			if said := strings.Contains(g1PolicyComment(t, r.rig), "- "+memory.String()); said != (len(c.found) > 0) {
				t.Errorf("the comment names the fact: %v", said)
			}
		})
	}
}

// The builder gets main as it is now, and main with the change.
func TestTheBuilderComparesMainWithMainAndTheChange(t *testing.T) {
	r := newObjectRig(t)
	g1Pull(r.rig, map[string]string{"k8s/a.yaml": "a: 1\n"})
	r.fj.Commit(repoFull, "main", "another change", map[string]string{"k8s/b.yaml": "b: 1\n"})
	if _, err := g1Policy(r.rig); err != nil {
		t.Fatal(err)
	}
	if r.before["k8s/a.yaml"] != "" || r.before["k8s/b.yaml"] != "b: 1\n" {
		t.Errorf("before = %v, want main with the other change alone", r.before)
	}
	if r.after["k8s/a.yaml"] != "a: 1\n" || r.after["k8s/b.yaml"] != "b: 1\n" || r.after["README.md"] != "repo\n" {
		t.Errorf("after = %v, want main with both changes", r.after)
	}
}

// A change whose objects cannot be built goes back to its writer, and never
// counts as harmless.
func TestAChangeThatDoesNotBuildGoesBackToItsWriter(t *testing.T) {
	r := newObjectRig(t)
	r.err = facts.Refused("k8s/platform does not build: no such file")
	g1Pull(r.rig, map[string]string{"k8s/a.yaml": "a: 1\n"})
	g, err := g1Policy(r.rig)
	if err != nil {
		t.Fatal(err)
	}
	if g.Class != "cluster" || len(g.Cheats) != 1 || !strings.Contains(g.Cheats[0], "k8s/platform does not build: no such file") {
		t.Fatalf("gate = %+v, want class cluster and one finding with the error", g)
	}

	r = newObjectRig(t)
	g1Pull(r.rig, map[string]string{"k8s/a.yaml": "a: 1\n"})
	r.fj.Commit(repoFull, "main", "the same file", map[string]string{"k8s/a.yaml": "a: 2\n"})
	if g, err = g1Policy(r.rig); err != nil {
		t.Fatal(err)
	}
	if g.Class != "cluster" || len(g.Cheats) != 1 || !strings.Contains(g.Cheats[0], "does not merge with main") || r.after != nil {
		t.Fatalf("gate = %+v, want class cluster, one finding on the merge and no build", g)
	}
}

// A builder that gives no answer fails the gate, which then runs again.
func TestABuilderWithNoAnswerFailsTheGate(t *testing.T) {
	r := newObjectRig(t)
	r.err = errors.New("the store did not answer")
	g1Pull(r.rig, map[string]string{"k8s/a.yaml": "a: 1\n"})
	if g, err := g1Policy(r.rig); err == nil {
		t.Fatalf("gate = %+v, want an error", g)
	}
}

// The facts are those of the commit whose checks passed. The pull request's
// state here still names that commit, while its branch holds another one.
func TestAHeadThatMovesBeforeTheBuildIsAMovedHead(t *testing.T) {
	r := newObjectRig(t)
	g1Pull(r.rig, map[string]string{"k8s/a.yaml": "a: 1\n"})
	path := fmt.Sprintf("/api/v1/repos/%s/pulls/%d", repoFull, r.pr)
	old, err := r.f.Call(t.Context(), http.MethodGet, path, nil, http.StatusOK)
	if err != nil {
		t.Fatal(err)
	}
	r.fj.Commit(repoFull, "g1-branch", "one more", map[string]string{"k8s/a.yaml": "a: 2\n"})
	r.fj.Handle("GET "+path, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(old) })
	g, err := g1Policy(r.rig)
	if !activityio.IsHeadMoved(err) || r.after != nil {
		t.Fatalf("gate = %+v, error %v, want a moved head and no build", g, err)
	}
}

// A gate that ran again after it posted its comment posts no second one.
func TestAPolicyGateThatRunsAgainPostsOneComment(t *testing.T) {
	r := newObjectRig(t)
	g1Pull(r.rig, map[string]string{"k8s/a.yaml": "a: 1\n"})
	for range 2 {
		if _, err := g1Policy(r.rig); err != nil {
			t.Fatal(err)
		}
	}
	g1PolicyComment(t, r.rig)
}
