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
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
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

// alertsRestarted is the rig's intake as factoryd builds it again after a
// restart: nothing of the old one's memory.
func alertsRestarted(r *alertRig) *factoryd.AlertIntake {
	return &factoryd.AlertIntake{User: hookUser, Password: hookPassword, Namespaces: r.kube, Projects: r.pg, Store: r.pg, Forgejo: r.f,
		Workflows: r.wf, Timeline: r.in.Timeline, Budget: func() policy.Budget { return budget }, Kube: r.kube, Namespace: factoryNamespace,
		Health: r.kube, Rolls: r.pg, Flux: r.kube, Jobs: r.kube, Claims: r.kube, SigNoz: r.sn, Spans: r.sn}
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
	if len(tasks) != 1 || tasks[0].Kind != "agent" || tasks[0].Source != factoryd.SourceAlert || tasks[0].Objective != strings.Replace(want, head, "", 1) ||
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

// The grace counts an unbroken run of False reads: Ready restarts it, and
// Unknown, Flux mid-reconcile, neither starts nor fires it.
func TestAFluxAlertsGraceCountsFalseReads(t *testing.T) {
	r, p := alertsFluxRig(t)
	unknown := func() { alertsFlux(r, "demo-staging", "Unknown", "Reconciliation in progress", alertsBrokenApplied) }
	for _, read := range []struct {
		at    time.Duration
		state func()
	}{
		{0, unknown}, {time.Minute, func() { alertsBroken(r) }}, {5 * time.Minute, func() { alertsReady(r) }}, {6 * time.Minute, func() { alertsBroken(r) }},
		{15 * time.Minute, func() { alertsBroken(r) }}, {16 * time.Minute, unknown},
	} {
		read.state()
		alertsPass(r.alerts, p, read.at)
		if n := alertsAllIssues(r); n != 0 {
			t.Fatalf("the read at +%s filed %d issues", read.at, n)
		}
	}
	alertsBroken(r)
	alertsPass(r.alerts, p, 16*time.Minute)
	if issues := alertsIssues(r, demoRepo); len(issues) != 1 || !strings.Contains(issues[0], "\n\nFiring since 2026-10-15T09:06:00Z.\n\n") {
		t.Fatalf("False ten minutes after the run's first: issues %q, want one firing since 09:06", issues)
	}
}

// A broken staging environment holds a promotion as a SigNoz alert does:
// the project's alerts endpoint reads the Flux alert's row while it fires,
// and nothing once the Kustomization is Ready again.
func TestAFluxAlertHoldsAPromotion(t *testing.T) {
	r, p := alertsFluxRig(t)
	alertsPass(r.alerts, p, 0)
	alertsPass(r.alerts, p, alertsFluxGrace)
	want := factoryd.ProjectAlert{Name: "Kustomization not Ready", Namespace: "demo-staging", Source: "flux", Since: alertsT0, Summary: alertsBrokenMessage}
	if got := alertsProjectAlerts(r, "demo-staging"); len(got) != 1 || got[0] != want {
		t.Fatalf("staging failing: %+v, want [%+v]", got, want)
	}
	alertsReady(r)
	alertsPass(r.alerts, p, 12*time.Minute)
	if got := alertsProjectAlerts(r, "demo-staging"); len(got) != 0 {
		t.Fatalf("staging Ready again: %+v, want none", got)
	}
}

// An alerts row whose filing failed is resolved all the same once its
// environment is Ready again, with no issue to tell; the next break waits
// out the grace again and files a fresh card, not under the old row.
func TestAFluxAlertResolvesARowWhoseFilingFailed(t *testing.T) {
	r, p := alertsFluxRig(t)
	heal := alertsFailCards(r, 1)
	alertsPass(r.alerts, p, 0)
	alertsPass(r.alerts, p, alertsFluxGrace)
	if rows, tasks := alertsRows(r), alertsTasks(r); len(rows) != 1 || len(tasks) != 0 {
		t.Fatalf("the failed filing: %d rows, %d cards; want 1, 0", len(rows), len(tasks))
	}
	heal()
	alertsReady(r)
	alertsPass(r.alerts, p, 11*time.Minute)
	if got := alertsRows(r)[0].Detail["resolved_at"]; got != "2026-10-15T09:11:00Z" || len(alertsComments(r)) != 0 {
		t.Fatalf("Ready again: resolved_at %v, comments %q; want 2026-10-15T09:11:00Z and none", got, alertsComments(r))
	}
	alertsBroken(r)
	alertsPass(r.alerts, p, 20*time.Minute)
	alertsPass(r.alerts, p, 29*time.Minute)
	if n, tasks := alertsAllIssues(r), alertsTasks(r); n != 1 || len(tasks) != 0 {
		t.Fatalf("failing again inside the grace: %d issues, %d cards; want only the failed filing's orphan issue", n, len(tasks))
	}
	alertsPass(r.alerts, p, 30*time.Minute)
	rows, tasks := alertsRows(r), alertsTasks(r)
	if len(rows) != 2 || len(tasks) != 1 || rows[1].Detail["starts_at"] != "2026-10-15T09:20:00Z" || rows[1].TaskID != tasks[0].ID ||
		tasks[0].IssueNumber != 2 || alertsAllIssues(r) != 2 {
		t.Fatalf("failing again past the grace: rows %+v, cards %+v, %d issues; want a second row since 09:20 with its card on issue #2",
			rows, tasks, alertsAllIssues(r))
	}
}

// A restart of factoryd forgets FluxPass's reads, not the alert: a fresh
// intake finds the open alert's start on its row, so a still failing
// environment says nothing more and Ready again comments the resolve.
func TestAFluxAlertKeepsItsStartAcrossARestart(t *testing.T) {
	r, p := alertsFluxRig(t)
	alertsPass(r.alerts, p, 0)
	alertsPass(r.alerts, p, alertsFluxGrace)
	restarted := alertsRestarted(r)
	alertsPass(restarted, p, 20*time.Minute)
	if n, c, rows := alertsAllIssues(r), alertsComments(r), alertsRows(r); n != 1 || len(c) != 0 || len(rows) != 1 {
		t.Fatalf("after the restart: %d issues, comments %q, %d rows; want 1, none, 1", n, c, len(rows))
	}
	alertsReady(r)
	alertsPass(restarted, p, 21*time.Minute)
	alertsBroken(r)
	alertsPass(restarted, p, 30*time.Minute)
	alertsPass(restarted, p, 39*time.Minute)
	if want := []string{"#1 Resolved at 2026-10-15T09:21:00Z"}; !slices.Equal(alertsComments(r), want) {
		t.Fatalf("resolved, then failing again inside the grace: comments %q, want %q", alertsComments(r), want)
	}
	alertsPass(restarted, p, 40*time.Minute)
	if want := []string{"#1 Resolved at 2026-10-15T09:21:00Z",
		"#1 The alert fired again at 2026-10-15T09:30:00Z.\n\n```\nvalue=" + alertsBrokenMessage + "\n```"}; !slices.Equal(alertsComments(r), want) || alertsAllIssues(r) != 1 {
		t.Fatalf("failing again past the grace: comments %q, %d issues; want %q, 1", alertsComments(r), alertsAllIssues(r), want)
	}
}

// Each cause of runner pods that do not start files one human card on the
// factory's own project, and a second pass files nothing more. A cause the
// spawner no longer sees resolves only once a runner pod started, its
// untouched card then closing as cleared; after a sweep and a restart the
// cause still seen keeps its row's start.
func TestRunnerPodsThatDoNotStartFileOneHumanCardPerCause(t *testing.T) {
	ctx := context.Background()
	r := newAlertRig(t, "alerts")
	alertsSeedProjects(r)
	refused := "the volume claim cache-ci-demo in factory-agents-ci-%d is Pending: ProvisioningFailed: the shared path needs its switch"
	claim := factoryd.RunnerHold{Key: "claim", Words: "a volume claim is not bound", At: alertsAt("2026-11-26T04:24:00Z"),
		Lines: []string{fmt.Sprintf(refused, 71), fmt.Sprintf(refused, 73)}}
	node := factoryd.RunnerHold{Key: "unscheduled", Words: "no node takes them", At: alertsAt("2026-11-26T04:24:30Z"),
		Lines: []string{"the runner pod in factory-agents-ci-72 waits: Unschedulable: 0/3 nodes are available: 3 Insufficient cpu."}}
	for _, now := range []string{"2026-11-26T04:25:00Z", "2026-11-26T04:26:00Z"} {
		if err := r.alerts.RunnerPass(ctx, []factoryd.RunnerHold{claim, node}, false, alertsAt(now)); err != nil {
			t.Fatal(err)
		}
	}
	cards := map[string]kernel.Task{}
	for _, row := range alertsRows(r) {
		cards[row.Fingerprint] = alertsTask(r, row.TaskID)
	}
	ask := "factoryd fires the alert “CI runner pods do not start: a volume claim is not bound” on factory"
	const why = "It may point at a fault on factory, and the cause lies in the cluster, which no agent works on."
	want := ask + "\n\n```\n" + ask + "\n```\n\n" +
		"Info: factoryd fires the alert CI runner pods do not start: a volume claim is not bound in namespace factory of project code.\n\n" +
		"Firing since 2026-11-26T04:24:00Z.\n\n" +
		"Value and annotations:\n\n```\nvalue=" + fmt.Sprintf(refused, 71) + "; and 1 more\n" +
		"action=fix what the runner pods wait on, in the cluster or its configuration. The alert clears once runner pods start again and none waits on its cause.\n```\n\n" +
		"Labels:\n\n```\nalertname=CI runner pods do not start: a volume claim is not bound\nnamespace=factory\n```\n\n" +
		"Filed by the factory from the factoryd alert ci/claim.\n\n" +
		"Choices:\n- Noted\n- Not now\n\n" +
		"The factory asks. Answer on the card in the console or in the chat's inbox, or close this issue once decided.\n\nFiled by the factory."
	c := cards["ci/claim"]
	if len(cards) != 2 || len(alertsTasks(r)) != 2 || c.Objective != want || c.Why != why || c.Kind != "human" || c.Status != "waiting-agent" ||
		c.Repository != codeRepo || cards["ci/unscheduled"].Kind != "human" || len(r.wf.Started()) != 0 ||
		!slices.Equal(alertsHeldLabels(r, c.ID), []string{"human", "bug"}) {
		t.Fatalf("cards %+v, started %v; want two held human cards on the code repository, the claim's:\n%s", cards, r.wf.Started(), want)
	}

	if err := r.alerts.RunnerPass(ctx, []factoryd.RunnerHold{claim}, false, alertsAt("2026-11-26T04:27:00Z")); err != nil {
		t.Fatal(err)
	}
	if row := alertsRow(r, "ci/unscheduled"); row.Detail["resolved_at"] != nil {
		t.Fatalf("no runner pod runs and jobs wait: row %+v, want it still firing", row)
	}
	if err := r.alerts.RunnerPass(ctx, []factoryd.RunnerHold{claim}, true, alertsAt("2026-11-26T04:28:00Z")); err != nil {
		t.Fatal(err)
	}
	if err := r.alerts.CloseCleared(ctx); err != nil {
		t.Fatal(err)
	}
	gone, kept := alertsTask(r, cards["ci/unscheduled"].ID), alertsTask(r, c.ID)
	if gone.Status != "closed" || gone.ClosingReason != "The alert cleared at 2026-11-26T04:28:00Z." || kept.Status != "waiting-agent" {
		t.Fatalf("a runner pod runs: the node card %s for %q, the claim card %s; want the node card closed as cleared, the claim card waiting",
			gone.Status, gone.ClosingReason, kept.Status)
	}

	alertsSweep(r, "2026-11-26T04:29:00Z")
	later := claim
	later.At = alertsAt("2026-11-26T04:30:00Z")
	if err := alertsRestarted(r).RunnerPass(ctx, []factoryd.RunnerHold{later}, false, alertsAt("2026-11-26T04:31:00Z")); err != nil {
		t.Fatal(err)
	}
	if row := alertsRow(r, "ci/claim"); !alertsFires(row) || row.Detail["starts_at"] != "2026-11-26T04:24:00Z" || len(alertsTasks(r)) != 2 || len(alertsComments(r)) != 0 {
		t.Fatalf("after the sweep and a restart: row %+v, %d cards, comments %q; want the claim still firing from 04:24, no new card",
			row, len(alertsTasks(r)), alertsComments(r))
	}
}
