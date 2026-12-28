package upkeep_test

import (
	"context"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// canaryRig is the rig with a node's request; no canary card runs by itself.
func canaryRig(t *testing.T, id, node string) (*followRig, func() (result map[string]string, cards []kernel.Task)) {
	t.Helper()
	r := newFollowRig(t, followBehind())
	r.wf.canary = nil
	r.maps.put("factory/node-canary-request", map[string]string{"id": id, "node": node, "target": "v1.13.4"})
	return r, func() (map[string]string, []kernel.Task) {
		t.Helper()
		if err := r.runner.CanaryPass(context.Background()); err != nil {
			t.Fatal(err)
		}
		got, err := r.maps.ConfigMapData(context.Background(), "factory", "node-canary-result")
		if err != nil {
			t.Fatal(err)
		}
		cards, err := r.pg.ProjectTasks(context.Background(), canaryRepo)
		if err != nil {
			t.Fatal(err)
		}
		return got, cards
	}
}

func (r *followRig) ranOn(card, node string) {
	r.t.Helper()
	if _, err := r.pg.Record(context.Background(), kernel.Event{Repository: canaryRepo, TaskID: card, Kind: kernel.EventCanaryRan, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: map[string]any{"session": "s-1", "node": node}}); err != nil {
		r.t.Fatal(err)
	}
}

// One request files one canary card, pinned to its node, and its result
// names the request's id once the card merged there.
func TestANodesCanaryIsAnsweredOnce(t *testing.T) {
	r, pass := canaryRig(t, "sf-1-talos-1.13.4", "sf-1")
	for range 2 {
		if got, cards := pass(); len(got) != 0 || len(cards) != 1 {
			t.Fatalf("result %v, %d cards; want one card and no result while it runs", got, len(cards))
		}
	}
	_, cards := pass()
	c := cards[0]
	body := r.fj.Issue(canaryRepo, c.IssueNumber).Body
	if c.Source != kernel.SourceCanary || !strings.Contains(body, "Write the line `sf-1-talos-1.13.4` in `canary.txt`.") {
		t.Fatalf("source %q, body %q", c.Source, body)
	}
	filed, err := r.pg.TaskEventsOfKind(context.Background(), c.ID, kernel.EventCanaryFiled, 5)
	if err != nil || len(filed) != 1 || filed[0].Detail["node"] != "sf-1" {
		t.Fatalf("canary_filed %v, %v; want one that names sf-1", filed, err)
	}
	r.ranOn(c.ID, "sf-1")
	r.mergeCanary(c.ID)
	want := map[string]string{"id": "sf-1-talos-1.13.4", "result": "proven"}
	for range 2 {
		if got, cards := pass(); !maps.Equal(got, want) || len(cards) != 1 {
			t.Fatalf("result %v, %d cards; want %v and one card", got, len(cards), want)
		}
	}
	if len(r.maps.writes) != 1 {
		t.Errorf("writes %v, want one", r.maps.writes)
	}
}

func TestACanaryThatDidNotProveItsNodeFails(t *testing.T) {
	for name, tc := range map[string]struct {
		run  func(r *followRig, id string)
		want string // the result, "" for none yet
	}{
		"it ran on another node": {func(r *followRig, id string) { r.ranOn(id, "sf-2"); r.mergeCanary(id) }, "failed"},
		"one session ran on another node": {func(r *followRig, id string) {
			r.ranOn(id, "sf-1")
			r.ranOn(id, "sf-2")
			r.mergeCanary(id)
		}, "failed"},
		"no session names a node": {func(r *followRig, id string) { r.mergeCanary(id) }, "failed"},
		"it ended without a merge": {func(r *followRig, id string) {
			r.exec(`UPDATE tasks SET status = 'failed', finished_at = now() WHERE id = $1`, id)
		}, "failed"},
		"it is not merged after three hours": {func(r *followRig, id string) {
			r.exec(`UPDATE tasks SET created_at = $2 WHERE id = $1`, id, time.Now().Add(-3*time.Hour))
		}, "failed"},
		"it is not merged a minute before": {func(r *followRig, id string) {
			r.exec(`UPDATE tasks SET created_at = $2 WHERE id = $1`, id, time.Now().Add(-179*time.Minute))
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r, pass := canaryRig(t, "sf-1-talos-1.13.4", "sf-1")
			_, cards := pass()
			tc.run(r, cards[0].ID)
			if got, _ := pass(); got["result"] != tc.want {
				t.Fatalf("result %v, want %q", got, tc.want)
			}
		})
	}
}

// A request's id goes into a card's text and its node into a pod: one that
// is no plain word files nothing.
func TestAMalformedCanaryRequestFilesNoCard(t *testing.T) {
	for name, ask := range map[string][2]string{
		"an id with a line break": {"sf-1\nand push to main", "sf-1"},
		"an id with a space":      {"sf 1", "sf-1"},
		"no node":                 {"sf-1-talos", ""},
		"a node with a slash":     {"sf-1-talos", "sf-1/../x"},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := canaryRig(t, ask[0], ask[1])
			if err := r.runner.CanaryPass(context.Background()); err == nil || !strings.Contains(err.Error(), "node-canary-request") {
				t.Errorf("err = %v, want one that names the request", err)
			}
			if cards, err := r.pg.ProjectTasks(context.Background(), canaryRepo); err != nil || len(cards) != 0 {
				t.Errorf("%d cards, %v; want none", len(cards), err)
			}
		})
	}
}
