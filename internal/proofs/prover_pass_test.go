package proofs_test

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

const proverClassYAML = `  prover:
    session: report
    models: [small, big]
    session_model: big
    supervisor_model: big
    time: {agent_time: 190m, check_in: 0s}
    tools: {file_proofs: {}, manual: {}}
`

// workflowLog records the workflows started, and starts none.
type workflowLog struct {
	factoryd.Workflows
	mu      sync.Mutex
	started []string
}

func (w *workflowLog) Start(_ context.Context, id string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.started = append(w.started, id)
	return nil
}

func (w *workflowLog) Reopen(context.Context, string, string, activityio.TaskSignal) error {
	return nil
}

func (w *workflowLog) starts() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.started)
}

// newProverRig is a rig under a policy that has the prover class, its
// workflows recorded.
func newProverRig(t *testing.T) (*rig, *workflowLog) {
	t.Helper()
	r := newRig(t, false)
	files, err := policy.ReadDir("../policy/testdata/tree")
	if err != nil {
		t.Fatal(err)
	}
	files[policy.FilePolicy] = []byte(strings.Replace(string(files[policy.FilePolicy]), "\nprices:", "\n"+proverClassYAML+"prices:", 1))
	tree, err := policy.ParseTree(files)
	if err != nil {
		t.Fatal(err)
	}
	tree.Projects = map[string]policy.ProjectConfig{"repo": {Repository: repoFull, Objects: policy.ObjectsFactory}}
	v, _, err := r.pg.RecordPolicy(context.Background(), "prover", tree)
	if err != nil {
		t.Fatal(err)
	}
	wf := &workflowLog{}
	r.cfg.Policy = func() policy.Version { return v }
	r.cfg.PolicyVersion = func(context.Context, int64) (policy.Version, bool, error) { return v, true, nil }
	r.cfg.Workflows = wf
	r.build()
	return r, wf
}

func TestThePassOpensTheProverOnceTheFoundationIsDone(t *testing.T) {
	r, wf := newProverRig(t)
	ctx := context.Background()
	r.watch()
	r.seedPlan(filingPlan(), "done")
	base := "c-base-" + r.task
	r.cardOf(base, "base", "running")
	r.cardOf("c-sizes-"+r.task, "sizes", "queued")
	r.cardOf("c-integ-"+r.task, "integ", "queued")
	prover := func() (kernel.Task, bool) {
		got, ok, err := r.pg.ReportOf(ctx, r.plan(), kernel.SourceProver)
		if err != nil {
			t.Fatal(err)
		}
		return got, ok
	}
	r.runner.CriteriaPass(ctx)
	if _, ok := prover(); ok || len(wf.starts()) != 0 {
		t.Fatalf("a prover before the foundation is done; started %v", wf.starts())
	}
	if err := r.pg.TransitionTask(ctx, base, []string{"running"}, "done"); err != nil {
		t.Fatal(err)
	}
	r.runner.CriteriaPass(ctx)
	r.runner.CriteriaPass(ctx)
	got, ok := prover()
	if !ok || got.Parent != r.plan() || !slices.Equal(got.RequiredCapabilities, []string{policy.ClassProver}) || got.Track != policy.TrackDirect ||
		got.SHA != r.mainHead() || got.Status != "queued" || got.Source != kernel.SourceProver {
		t.Fatalf("prover = %+v, %v", got, ok)
	}
	if !slices.Equal(wf.starts(), []string{got.ID}) {
		t.Fatalf("started = %v, want the prover once", wf.starts())
	}
}
