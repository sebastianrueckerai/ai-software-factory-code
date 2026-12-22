package roll_test

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// The push of a roll is the time of its commit: it starts no CI run.
// A commit that changed the control-plane image in both manifests rolls both
// Deployments: each gets its row, its times and its metrics as soon as it is
// live on the new image, the one still rolling is waited for. A watcher started
// again finds the rows and emits nothing twice.
func TestAnImageRollIsRecordedForEachDeploymentWhenItIsLive(t *testing.T) {
	w := newGrWatch(t, time.Hour)
	pins := grOldPins()
	pins.factoryd, pins.gateway = grNew, grNew
	sha := w.roll(pins, "2026-09-28T10:05:40Z")
	gw := grRegistry + "factory-gateway@" + grNew
	w.deploy("factoryd", grDeployment("2026-09-28T08:00:00Z", "2026-09-28T08:02:00Z", grRegistry+"factory-gateway@"+grOld))
	w.deploy("factory-gateway", grDeployment("2026-09-28T10:07:11Z", "2026-09-28T10:08:02Z", gw))

	w.step()

	gateway := factoryd.Roll{SHA: sha, Image: "gateway", Deployment: "factory-gateway",
		PushedAt: grT("2026-09-28T10:05:40Z"), AppliedAt: grT("2026-09-28T10:07:11Z"), LiveAt: grT("2026-09-28T10:08:02Z")}
	if got := w.rows(); !reflect.DeepEqual(got, map[string]factoryd.Roll{sha + "/gateway": gateway}) {
		t.Fatalf("rows after the gateway went live %+v", got)
	}

	w.deploy("factoryd", grDeployment("2026-09-28T10:07:10Z", "", gw))
	w.step()
	if got := w.rows(); len(got) != 1 {
		t.Fatalf("factoryd recorded while still rolling: %+v", got)
	}

	w.deploy("factoryd", grDeployment("2026-09-28T10:07:10Z", "2026-09-28T10:09:50Z", gw))
	w.steps(2)

	factorydRoll := factoryd.Roll{SHA: sha, Image: "factoryd", Deployment: "factoryd",
		PushedAt: grT("2026-09-28T10:05:40Z"), AppliedAt: grT("2026-09-28T10:07:10Z"), LiveAt: grT("2026-09-28T10:09:50Z")}
	if got, want := w.rows(), map[string]factoryd.Roll{sha + "/gateway": gateway, sha + "/factoryd": factorydRoll}; !reflect.DeepEqual(got, want) {
		t.Fatalf("rows %+v, want %+v", got, want)
	}
	for _, line := range []string{
		" roll " + sha + " factory-gateway live (gateway): push to apply 91 s, apply to ready 51 s\n",
		" roll " + sha + " factoryd live (factoryd): push to apply 90 s, apply to ready 160 s\n",
	} {
		if !strings.Contains(w.logs.String(), line) {
			t.Fatalf("log %q lacks %q", w.logs.String(), line)
		}
	}
	for name, want := range map[string]map[string]grPoint{
		"factory.roll.duration": {"deployment=factory-gateway": {1, 142}, "deployment=factoryd": {1, 250}},
		"factory.roll.apply":    {"deployment=factory-gateway": {1, 91}, "deployment=factoryd": {1, 90}},
		"factory.roll.ready":    {"deployment=factory-gateway": {1, 51}, "deployment=factoryd": {1, 160}},
	} {
		if got := w.reader(name); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s %v, want %v", name, got, want)
		}
	}
	reads := w.reads("factoryd") + w.reads("factory-gateway")
	w.step()
	if got := w.reads("factoryd") + w.reads("factory-gateway"); got != reads {
		t.Fatalf("a recorded roll read the Deployments again: %d reads, had %d", got, reads)
	}

	w.restart(time.Hour)
	w.steps(2)

	if got := w.rows(); len(got) != 2 {
		t.Fatalf("rows after a restart %+v, want the two as they were", got)
	}
	for _, name := range []string{"factory.roll.duration", "factory.roll.apply", "factory.roll.ready"} {
		if got := w.reader(name); len(got) != 0 {
			t.Fatalf("%s emitted %v again after a restart", name, got)
		}
	}
}

// A change of the gate image rolls both of its references: factoryd, whose
// env names it, and the factory's own gate, whose Deployment lives in its own
// namespace. Each is read where it lives and gets its row once it is live.
func TestAGateRollIsReadInEachOfItsDeploymentsNamespaces(t *testing.T) {
	w := newGrWatch(t, time.Hour)
	pins := grOldPins()
	pins.gate = grNew
	sha := w.roll(pins, "2026-09-28T10:05:40Z")
	gate := grRegistry + "gate@" + grNew
	gateDeployment := "/apis/apps/v1/namespaces/factory-agents-gate-factory/deployments/gate"
	w.deploy("factoryd", grDeployment("2026-09-28T10:07:10Z", "2026-09-28T10:09:50Z", grRegistry+"factory-gateway@"+grOld, gate))
	w.api.Put(gateDeployment, grDeployment("2026-09-28T10:07:10Z", "", gate))

	w.step()
	factorydRoll := factoryd.Roll{SHA: sha, Image: "gate", Deployment: "factoryd",
		PushedAt: grT("2026-09-28T10:05:40Z"), AppliedAt: grT("2026-09-28T10:07:10Z"), LiveAt: grT("2026-09-28T10:09:50Z")}
	if got := w.rows(); !reflect.DeepEqual(got, map[string]factoryd.Roll{sha + "/gate": factorydRoll}) {
		t.Fatalf("rows with the gate still rolling %+v, want factoryd's alone", got)
	}
	for _, r := range w.api.Requests() {
		if r.Path == "/apis/apps/v1/namespaces/factory/deployments/gate" {
			t.Fatalf("the gate's Deployment was read in the factory's namespace")
		}
	}

	w.api.Put(gateDeployment, grDeployment("2026-09-28T10:07:10Z", "2026-09-28T10:11:00Z", gate))
	w.steps(2)
	gateRoll := factoryd.Roll{SHA: sha, Image: "gate-factory", Deployment: "gate",
		PushedAt: grT("2026-09-28T10:05:40Z"), AppliedAt: grT("2026-09-28T10:07:10Z"), LiveAt: grT("2026-09-28T10:11:00Z")}
	if got, want := w.rows(), map[string]factoryd.Roll{sha + "/gate": factorydRoll, sha + "/gate-factory": gateRoll}; !reflect.DeepEqual(got, want) {
		t.Fatalf("rows %+v, want %+v", got, want)
	}
	durations := w.reader("factory.roll.duration")
	for deployment, want := range map[string]grPoint{"deployment=factoryd": {1, 250}, "deployment=gate": {1, 320}} {
		if got := durations[deployment]; got != want {
			t.Errorf("factory.roll.duration of %s = %v, want %v", deployment, got, want)
		}
	}
}
