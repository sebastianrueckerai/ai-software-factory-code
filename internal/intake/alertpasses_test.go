package intake_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// alertsT0 is the first Flux pass of a test.
var alertsT0 = time.Date(2026, 10, 15, 9, 0, 0, 0, time.UTC)

// alertsFluxGrace is how long an applied Kustomization reads False before
// its alert fires: ten of its one-minute reconciles.
const alertsFluxGrace = 10 * time.Minute

const (
	alertsBrokenMessage = `Secret/demo-staging/db dry-run failed: secrets "db" not found`
	alertsBrokenApplied = "deploy@sha1:5f6d735b077a3bd077e556109d5651d4abfb8456"
	alertsReadyApplied  = "deploy@sha1:0d805847b1c58eed2c5524a91e5c009f895ffdc0"
)

// alertsFlux stores demo-app's Kustomization in namespace with Ready
// status ready, its message and its last applied revision.
func alertsFlux(r *alertRig, namespace, ready, message, applied string) {
	alertsKustomization(r, namespace, "demo-app", fmt.Sprintf(`{"status":{"conditions":[{"type":"Ready","status":%q,"message":%q}],
		"lastAppliedRevision":%q}}`, ready, message, applied))
}

// alertsBroken makes demo-staging's Kustomization read False since its
// last apply; alertsReady makes it Ready again.
func alertsBroken(r *alertRig) {
	alertsFlux(r, "demo-staging", "False", alertsBrokenMessage, alertsBrokenApplied)
}

func alertsReady(r *alertRig) {
	alertsFlux(r, "demo-staging", "True", "Applied revision: "+alertsReadyApplied, alertsReadyApplied)
}

// alertsFluxRig is the alert rig with demo-app's environments:
// deploy/staging applied once and now failing, deploy/prod never written
// by a green build; and that project as FluxPass takes it.
func alertsFluxRig(t *testing.T) (*alertRig, kernel.Project) {
	t.Helper()
	r := newAlertRig(t, "alerts")
	alertsBroken(r)
	alertsFlux(r, "demo-prod", "False", "kustomization path not found: stat /tmp/kustomization-103304189/deploy/prod: no such file or directory", "")
	return r, kernel.Project{Name: "demo-app", Environments: []kernel.Environment{{Namespace: "demo-staging", Path: "deploy/staging"},
		{Namespace: "demo-prod", Path: "deploy/prod"}}}
}

// alertsPass runs in's FluxPass on p at offset after alertsT0.
func alertsPass(in *factoryd.AlertIntake, p kernel.Project, offset time.Duration) {
	in.FluxPass(context.Background(), p, alertsT0.Add(offset))
}

// An environment whose Kustomization applied once and reads False files
// one agent card once it has read so for the grace; Ready again comments
// the resolve once, and a path no green build wrote raises nothing.
func TestAFluxAlertFiresAfterTheGraceAndResolves(t *testing.T) {
	r, p := alertsFluxRig(t)
	for _, at := range []time.Duration{0, time.Minute, alertsFluxGrace - time.Second} {
		alertsPass(r.alerts, p, at)
	}
	if n, rows := alertsAllIssues(r), alertsRows(r); n != 0 || len(rows) != 0 {
		t.Fatalf("inside the grace: %d issues, rows %+v; want none", n, rows)
	}
	alertsPass(r.alerts, p, alertsFluxGrace)
	head := "Why: The alert Kustomization not Ready fires on demo-staging and may point at a fault there.\n\nSummary: The agent reads the alert, finds the cause and fixes it, or shows that the alert is noise. The alert resolves once the fault is gone.\n\n---\n\n"
	want := "Look into the alert Kustomization not Ready on demo-staging\n\n" + head +
		"Flux fires the alert Kustomization not Ready in namespace demo-staging of project demo-app.\n\n" +
		"Firing since 2026-10-15T09:00:00Z.\n\n" +
		"Value and annotations:\n\n```\nvalue=" + alertsBrokenMessage + "\n" +
		"action=fix on main what Flux's message names: main's green builds write deploy/staging to the deploy branch, which Flux applies to demo-staging. " +
		"A cause outside the repository is a question for a human.\n" +
		"applied=" + alertsBrokenApplied + "\n```\n\n" +
		"Labels:\n\n```\nalertname=Kustomization not Ready\nkustomization=demo-app\nnamespace=demo-staging\npath=deploy/staging\n```\n\n" +
		"Filed by the factory from the Flux alert flux/demo-staging/demo-app."
	if issues := alertsIssues(r, demoRepo); len(issues) != 1 || issues[0] != want || alertsAllIssues(r) != 1 {
		t.Fatalf("issues %q, want one on demo-app/demo-app:\n%s", issues, want)
	}
	tasks := alertsTasks(r)
	if len(tasks) != 1 || tasks[0].Kind != "agent" || tasks[0].Source != kernel.SourceAlert || tasks[0].Objective != strings.Replace(want, head, "", 1) ||
		tasks[0].AlertFingerprint != "flux/demo-staging/demo-app" || !slices.Equal(r.wf.Started(), []string{tasks[0].ID}) {
		t.Fatalf("cards %+v, started %v; want one agent card started", tasks, r.wf.Started())
	}
	rows := alertsRows(r)
	if len(rows) != 1 || rows[0].Kind != factoryd.AlertSigNoz || rows[0].Source != "Kustomization not Ready" || rows[0].TaskID != tasks[0].ID ||
		rows[0].Detail["starts_at"] != "2026-10-15T09:00:00Z" {
		t.Fatalf("alert rows %+v", rows)
	}
	alertsPass(r.alerts, p, alertsFluxGrace+time.Minute)
	if n, c, rows := alertsAllIssues(r), alertsComments(r), alertsRows(r); n != 1 || len(c) != 0 || len(rows) != 1 {
		t.Fatalf("still failing: %d issues, comments %q, %d rows; want 1, none, 1", n, c, len(rows))
	}
	alertsReady(r)
	alertsPass(r.alerts, p, 12*time.Minute)
	alertsPass(r.alerts, p, 13*time.Minute)
	if want := []string{"#1 Resolved at 2026-10-15T09:12:00Z"}; !slices.Equal(alertsComments(r), want) || alertsAllIssues(r) != 1 {
		t.Fatalf("Ready again: comments %q, %d issues; want %q, 1", alertsComments(r), alertsAllIssues(r), want)
	}
}
