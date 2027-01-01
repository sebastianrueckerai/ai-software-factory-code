package upkeep_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/taskflow"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// cardRun is the whole run of a part's card in a bubble of fake time: its
// workflow over the real activities of the update and of factoryd, whose answers
// of a human go through the real Act and KeepRoll.
type cardRun struct {
	*followRig
	t      *testing.T
	env    *testsuite.TestWorkflowEnvironment
	runner *factoryd.Runner
	id     string
}

type cardKube struct{ kube.Kube }

func (cardKube) DeleteNamespace(context.Context, string) error { return nil }

func (cardKube) PersistentVolumes(context.Context) ([]kube.PersistentVolume, error) { return nil, nil }

type cardSignals struct {
	factoryd.Workflows
	env *testsuite.TestWorkflowEnvironment
}

func (cardSignals) Start(context.Context, string) error { return nil }

func (cardSignals) Alive(context.Context, string) (bool, error) { return true, nil }

func (s cardSignals) Signal(_ context.Context, _, name string, sig activityio.TaskSignal) error {
	s.env.SignalWorkflow(name, sig)
	return nil
}

// runCard runs the card of litellm to its end. at are what happens so long after
// its start.
func (r *followRig) runCard(at map[time.Duration]func(*cardRun)) (final, reason string) {
	r.t.Helper()
	r.mustRun("cron")
	id := r.card("litellm").ID
	r.exec(`UPDATE tasks SET status = 'queued', admitted_at = now() WHERE id = $1`, id)
	synctest.Test(r.t, func(t *testing.T) {
		var ts testsuite.WorkflowTestSuite
		c := &cardRun{followRig: r, t: t, env: ts.NewTestWorkflowEnvironment(), id: id}
		c.env.SetTestTimeout(30 * 24 * time.Hour)
		c.env.SetWorkerOptions(worker.Options{DeadlockDetectionTimeout: time.Hour})
		cfg := factorydtest.Config(r.followRigPolicy)
		cfg.Workflows = cardSignals{env: c.env}
		hub := &factoryd.LiteLLMAdmin{BaseURL: "http://hub.test", MasterKey: "mk", HTTP: &http.Client{Transport: noKeys{}}}
		var err error
		if c.runner, err = factoryd.NewRunner(cfg, r.pg, cardKube{}, r.f, &factoryd.Completion{Store: r.pg, Forgejo: r.f, LiteLLM: hub}, r.runner.Timeline.Objects, &factoryd.SupervisorModel{}); err != nil {
			t.Fatal(err)
		}
		defer c.runner.WaitRungs()
		c.runner.RegisterActivities(c.env)
		upkeep.Register(c.env, r.runner)
		c.env.RegisterWorkflowWithOptions(taskflow.TaskWorkflow{Config: c.runner.WorkflowConfig}.Run, workflow.RegisterOptions{Name: "TaskWorkflow"})
		for d, f := range at {
			c.env.RegisterDelayedCallback(func() { f(c) }, d)
		}
		c.env.ExecuteWorkflow("TaskWorkflow", id)
		if err := c.env.GetWorkflowError(); err != nil {
			t.Fatal(err)
		}
		_ = c.env.GetWorkflowResult(&final)
	})
	k, _, err := r.pg.Task(context.Background(), id)
	if err != nil {
		r.t.Fatal(err)
	}
	return final, k.ClosingReason
}

func (r *followRig) followRigPolicy() policy.Version { return r.runner.Policy() }

type noKeys struct{}

func (noKeys) RoundTrip(req *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(`{"data":[]}`)), Request: req}, nil
}

// stop is the case that waits for a human now.
func (c *cardRun) stop() cases.Case {
	c.t.Helper()
	open, err := c.pg.OpenCasesOf(context.Background(), c.id)
	if err != nil || len(open) != 1 || open[0].Status != cases.CaseAtHuman {
		c.t.Fatalf("cases %+v, %v; want one at the human", open, err)
	}
	return open[0]
}

// said is what the human reads on the card's issue about the case that waits,
// without the comment's hidden last line.
func (c *cardRun) said() string {
	c.t.Helper()
	all := c.issue().Comments
	body, _, _ := strings.Cut(all[len(all)-1].Body, "\n\n<!-- factoryd ")
	return body
}

func (c *cardRun) issue() *forgetest.Issue {
	c.t.Helper()
	k, _, err := c.pg.Task(context.Background(), c.id)
	if err != nil {
		c.t.Fatal(err)
	}
	return c.fj.Issue(followRepo, k.IssueNumber)
}

// answer is a human's press on the case that waits, with its refusal.
func (c *cardRun) answer(action string) error {
	_, err := c.runner.Act(context.Background(), factoryd.ActInput{TaskID: c.id, CaseID: c.stop().ID, By: "sebastian", Rung: 3, Res: cases.Resolution{Action: action}})
	return err
}

func (c *cardRun) paused() bool {
	c.t.Helper()
	p, err := c.pg.Pause(context.Background())
	if err != nil {
		c.t.Fatal(err)
	}
	return p.CardID == c.id
}

// A data move that holds asks the guard for each of its phases, pauses the factory
// from before its merge to its end, and ends done.
func TestACardOfADataMoveThatHoldsEndsDone(t *testing.T) {
	r := newFollowRig(t, followBehind(), provenData)
	r.guardScript(nil)
	paused := []bool{}
	r.maps.answer = func(all map[string]map[string]string) {
		p, err := r.pg.Pause(context.Background())
		if err != nil {
			t.Error(err)
		}
		paused = append(paused, p.CardID == all["factory/part-move"]["id"])
	}
	final, reason := r.runCard(nil)
	if final != "done" || reason != "the cluster runs the new versions, and its test passed" {
		t.Errorf("the card ended %s: %q", final, reason)
	}
	if want := []string{"backup", "merge", "merge", "ended"}; !slices.Equal(r.maps.writes, want) || slices.Contains(paused, false) {
		t.Errorf("the guard was asked %v under a pause %v, want %v, each under it", r.maps.writes, paused, want)
	}
	if p, err := r.pg.Pause(t.Context()); err != nil || p.CardID != "" {
		t.Errorf("the pause after the card: %+v, %v", p, err)
	}
}

// The restore worked and its revert does not merge. Keep the change is refused
// then, a close of the card asks again, and the pause stands all the time. The
// card ends once main holds the old version and the guard let Flux go on.
func TestACardWhoseDataIsRestoredEndsWithItsReturnAlone(t *testing.T) {
	r := newFollowRig(t, followBehind(), provenData)
	r.statuses(followFluxRed, followFluxGreen)
	g := r.guardScript(nil)
	repo := r.fj.Repo(followRepo)
	token := r.f.Seeded[policy.SecretGate]
	r.maps.answer = func(all map[string]map[string]string) {
		if all["factory/part-move"]["phase"] == "restore" { // main asks for an approval that the factory cannot give
			delete(r.f.Seeded, policy.SecretGate)
			r.fj.Edit(func() {
				repo.Protections["main"] = map[string]any{"enable_merge_whitelist": true, "merge_whitelist_usernames": []any{r.fj.BotUser}, "required_approvals": 1.0}
			})
		}
	}
	const wayOut = "The new version cannot stay. %s, then choose “Merge the revert”.\n\nChoose an answer of this card on the board. A reply alone changes nothing."
	stands := func(c *cardRun, said, act string) {
		if !c.paused() || g.state["held"] != c.id || !strings.Contains(c.said(), said) || !strings.HasSuffix(c.said(), fmt.Sprintf(wayOut, act)) {
			t.Errorf("paused %v, guard %v, case %q", c.paused(), g.state, c.said())
		}
		if err := c.answer(cases.ActKeepRoll); err == nil || !strings.Contains(err.Error(), "the change cannot stay") {
			t.Errorf("Keep the change: %v, want it refused", err)
		}
	}
	final, reason := r.runCard(map[time.Duration]func(*cardRun){
		20 * time.Hour: func(c *cardRun) {
			stands(c, "The move failed: ", "Remove the cause")
			if err := c.answer(cases.ActClose); err != nil {
				t.Error(err)
			}
			if n := c.issue(); n.State != "closed" {
				t.Errorf("the issue is %s after the close", n.State)
			}
			c.env.SignalWorkflow(stepnames.SignalIssueClosed, activityio.TaskSignal{Author: "sebastian"})
		},
		30 * time.Hour: func(c *cardRun) {
			stands(c, "The move cannot end: ", "Follow “By hand” in k8s/platform/part-guard/README.md")
			r.f.Seeded[policy.SecretGate] = token
			if err := c.answer(cases.ActMergeRevert); err != nil {
				t.Error(err)
			}
		},
	})
	if final != "failed" || !strings.HasSuffix(reason, "The factory put 1.102.4 back") || g.state["held"] != "" || g.state["touched"] != "" {
		t.Errorf("the card ended %s: %q over the guard's %v", final, reason, g.state)
	}
	if p, err := r.pg.Pause(t.Context()); err != nil || p.CardID != "" {
		t.Errorf("the pause after the card: %+v, %v", p, err)
	}
	if !slices.Contains(r.maps.writes, "reverted") || slices.Contains(r.maps.writes, "ended") {
		t.Errorf("the guard was asked %v, want reverted and never ended", r.maps.writes)
	}
}

// The pin of the nodes is back and their job never rests: 6 hours after the
// merge the pause ends and a human is asked, whom the real KeepRoll would refuse.
// The card ends once the job rests.
func TestACardOfTheNodesEndsItsPauseBeforeItAsks(t *testing.T) {
	r := newFollowRig(t, followBehind(), func(parts []policy.Part) { parts[0].NodeJob = true })
	state := map[string]string{"phase": "waiting", "node": "sf-2", "failed_litellm": "1.108.17", "seen_litellm": "1.102.4"}
	r.maps.read = func(all map[string]map[string]string) { all["node-update/state"] = state }
	final, reason := r.runCard(map[time.Duration]func(*cardRun){
		5 * time.Hour: func(c *cardRun) {
			if !c.paused() {
				t.Error("the pause ended while the job works on a node")
			}
		},
		8 * time.Hour: func(c *cardRun) {
			if c.paused() || !strings.Contains(c.said(), "6 hours after the merge, the job node-update still works on sf-2 (waiting)") || !strings.Contains(c.said(), "A close of this card ends it as it is") {
				t.Errorf("paused %v, case %q", c.paused(), c.said())
			}
			if err := c.answer(cases.ActKeepRoll); err == nil {
				t.Error("Keep the change was taken after the revert merged")
			}
			state = map[string]string{"phase": "idle", "failed_litellm": "1.108.17", "seen_litellm": "1.102.4"}
			if err := c.answer(cases.ActMergeRevert); err != nil {
				t.Error(err)
			}
		},
	})
	if final != "failed" || !strings.HasSuffix(reason, "The factory put the pin of 1.102.4 back. No node runs 1.108.17") {
		t.Errorf("the card ended %s: %q", final, reason)
	}
}
