package intake_test

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/signoztest"
)

// alertsHeld reports whether row is a firing a rollout's window held, not
// filed and not judged yet.
func alertsHeld(row factoryd.Alert) bool {
	return row.Verdict == "" && row.Detail["roll_window"] != nil
}

// alertsKustomization stores the Flux Kustomization of JSON in namespace
// under name.
func alertsKustomization(r *alertRig, namespace, name, obj string) {
	r.api.Put("/apis/kustomize.toolkit.fluxcd.io/v1/namespaces/"+namespace+"/kustomizations/"+name, obj)
}

// alertsHelmRelease stores a HelmRelease of generation gen, its newest
// release deployed at deployed and Ready True for gen since ready.
func alertsHelmRelease(r *alertRig, namespace, name string, gen int, deployed, ready string) {
	r.api.Put("/apis/helm.toolkit.fluxcd.io/v2/namespaces/"+namespace+"/helmreleases/"+name, fmt.Sprintf(`{"metadata":{"generation":%d},
		"status":{"conditions":[{"type":"Ready","status":"True","observedGeneration":%d,"lastTransitionTime":%q}],
		"history":[{"lastDeployed":%q}]}}`, gen, gen, ready, deployed))
}

// alertsRestartRule is the alert name of the SigNoz rule the factory's
// rolls restart into, as k8s/alerts/5xx-rate.json names it.
func alertsRestartRule(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile("../../k8s/alerts/5xx-rate.json")
	if err != nil {
		t.Fatal(err)
	}
	var rule struct {
		Alert string `json:"alert"`
	}
	if err := json.Unmarshal(data, &rule); err != nil || rule.Alert == "" {
		t.Fatalf("the rule's alert %q: %v", rule.Alert, err)
	}
	return rule.Alert
}

// alertsCodeIssues are the issues of the code repository.
func alertsCodeIssues(r *alertRig) []string { return alertsIssues(r, codeRepo) }

// The rule k8s/alerts/5xx-rate.json defines, firing while a roll restarts a
// Deployment of the factory, is held: its row is written but no issue or
// card, a resolve inside the window is the roll's noise, and a firing past
// the window files. Another rule files at once; a firing held by a roll
// still running files once the window after it settled has closed.
func TestTheRestartRuleFiringInsideARollIsHeld(t *testing.T) {
	r := newAlertRig(t, "alerts")
	rule := alertsRestartRule(t)
	alertsDeployment(r, "factoryd", "2020-01-01T00:00:00Z", "2020-01-01T00:01:00Z")
	alertsDeployment(r, "factory-gateway", "2026-09-28T12:00:00Z", "2026-09-28T12:01:30Z")
	firing := func(fp, start string) (map[string]any, signoztest.Alert) {
		return alertsFiring(fp, rule, factoryNamespace, codeProject, start)
	}

	inside, listed := firing("fp-5xx", "2026-09-28T12:05:00Z")
	alertsDeliver(r, inside)
	rows := alertsRows(r)
	if len(rows) != 1 || rows[0].Verdict != "" || rows[0].TaskID == "" ||
		rows[0].Detail["roll_window"] != "Deployment factory/factory-gateway" || rows[0].Detail["applied"] != "2026-09-28T12:00:00Z" ||
		rows[0].Detail["settled"] != "2026-09-28T12:01:30Z" || rows[0].Detail["starts_at"] != "2026-09-28T12:05:00Z" {
		t.Fatalf("rows %+v, want 1 held row of the gateway's roll", rows)
	}
	if n, tasks := alertsAllIssues(r), alertsTasks(r); n != 0 || len(tasks) != 0 {
		t.Fatalf("inside the window: %d issues, %d cards; want none", n, len(tasks))
	}
	r.signoz.SetAlerts(listed)
	alertsSweep(r, "2026-09-28T12:11:29Z")
	if n, tasks := alertsAllIssues(r), alertsTasks(r); n != 0 || len(tasks) != 0 {
		t.Fatalf("a sweep inside the window: %d issues, %d cards; want none", n, len(tasks))
	}

	resolved := sigAlert("resolved", "fp-5xx", factoryNamespace, "2026-09-28T12:05:00Z", "2026-09-28T12:09:00Z")
	resolved["labels"].(map[string]string)["alertname"] = rule
	alertsDeliver(r, resolved)
	rows = alertsRows(r)
	if len(rows) != 1 || rows[0].Verdict != factoryd.VerdictNoise || rows[0].ResolvedBy != "factoryd" || rows[0].Detail["resolved_at"] != "2026-09-28T12:09:00Z" ||
		alertsAllIssues(r) != 0 || len(alertsTasks(r)) != 0 || len(alertsComments(r)) != 0 {
		t.Fatalf("resolved inside the window: rows %+v, %d issues, %d cards, comments %q; want 1 noise row by factoryd, nothing filed",
			rows, alertsAllIssues(r), len(alertsTasks(r)), alertsComments(r))
	}

	// the same fingerprint, a later start one second past the window: a
	// real firing, not that row's redelivery
	after, afterListed := firing("fp-5xx", "2026-09-28T12:11:31Z")
	alertsDeliver(r, after)
	if n, tasks := len(alertsCodeIssues(r)), alertsTasks(r); n != 1 || len(tasks) != 1 {
		t.Fatalf("one second past the window: %d issues, %d cards; want 1, 1", n, len(tasks))
	}

	restarts, restartsListed := alertsFiring("fp-restarts", "container restarts", factoryNamespace, codeProject, "2026-09-28T12:03:00Z")
	alertsDeliver(r, restarts)
	if n := len(alertsCodeIssues(r)); n != 2 {
		t.Fatalf("another rule inside the window: %d issues, want 2 (it files at once)", n)
	}

	alertsDeployment(r, "factory-gateway", "2026-09-28T12:00:00Z", "")
	running, runningListed := firing("fp-running", "2026-09-28T12:02:00Z")
	alertsDeliver(r, running)
	r.signoz.SetAlerts(afterListed, runningListed, restartsListed)
	alertsSweep(r, "2026-09-28T12:29:59Z")
	rows = alertsRows(r)
	if len(rows) != 4 || !alertsHeld(rows[3]) || rows[3].Detail["settled"] != nil || len(alertsCodeIssues(r)) != 2 {
		t.Fatalf("a roll still running, swept: rows %+v, %d issues; want 4 rows (the last held, not settled), 2 issues", rows, len(alertsCodeIssues(r)))
	}

	alertsDeployment(r, "factory-gateway", "2026-09-28T12:00:00Z", "2026-09-28T12:03:00Z")
	alertsSweep(r, "2026-09-28T12:12:59Z")
	if n := len(alertsCodeIssues(r)); n != 2 {
		t.Fatalf("a second before the window closes: %d issues, want 2", n)
	}
	alertsSweep(r, "2026-09-28T12:13:00Z")
	want := "Look into the alert 5xx rate above 5 % on factory\n\n" +
		"Why: The alert 5xx rate above 5 % fires on factory and may point at a fault there.\n\nSummary: The agent reads the alert, finds the cause and fixes it, or shows that the alert is noise. The alert resolves once the fault is gone.\n\n---\n\n" +
		"The alert fired while Deployment factory/factory-gateway rolled out and still fires 10m0s after the rollouts settled.\n\n" +
		"SigNoz fires the alert 5xx rate above 5 % in namespace factory of project code.\n\nFiring since 2026-09-28T12:02:00Z."
	issues := alertsCodeIssues(r)
	if rows = alertsRows(r); len(issues) != 3 || !strings.HasPrefix(issues[2], want) || len(rows) != 4 {
		t.Fatalf("the window closed: issues %q, %d rows; want 3 issues, the last beginning %q", issues, len(rows), want)
	}
	if task := alertsTask(r, rows[3].TaskID); task.ID == "" || task.AlertFingerprint != "fp-running" || len(alertsComments(r)) != 0 {
		t.Fatalf("the held row's card %q: %+v, comments %q; want fp-running's card under the row's id, no comment", rows[3].TaskID, task, alertsComments(r))
	}
}

// alertsInfraCard is the waiting human card of the project infra whose
// objective begins with ask; the zero task when there is none.
func alertsInfraCard(r *alertRig, ask string) kernel.Task {
	for _, task := range alertsTasks(r) {
		if strings.HasPrefix(task.Objective, ask) && task.Repository == alertsInfraRepo && task.Status == "waiting-agent" {
			return task
		}
	}
	return kernel.Task{}
}

// Every alert that starts inside a platform rollout's window is held, the
// factory's own Kustomization aside. An alert firing since before the push
// files at once, a held one that resolves is the rollout's noise, and one
// still firing files at the first sweep after the last window closes.
func TestAnAlertInsideAPlatformRolloutWaitsForItsWindow(t *testing.T) {
	r := newAlertRig(t, "alerts")
	alertsSeedProjects(r)
	alertsKustomization(r, "flux-system", "factory", `{"spec":{"interval":"10m"},
		"status":{"history":[{"firstReconciled":"2026-10-15T10:29:38Z","lastReconciled":"2026-10-15T10:39:38Z"}],
		"inventory":{"entries":[{"id":"factory_factory-gateway_apps_Deployment","v":"v1"},{"id":"factory_factoryd_apps_Deployment","v":"v1"}]}}}`)
	alertsKustomization(r, "flux-system", "flux-system", `{"spec":{"interval":"10m0s"},
		"status":{"history":[{"firstReconciled":"2026-10-15T10:35:51Z","lastReconciled":"2026-10-15T10:35:51Z"},
		{"firstReconciled":"2026-10-15T09:26:20Z","lastReconciled":"2026-10-15T10:29:10Z"}]}}`)
	alertsKustomization(r, "flux-system", "platform", `{"spec":{"interval":"10m"},
		"status":{"history":[{"firstReconciled":"2026-10-15T10:35:53Z","lastReconciled":"2026-10-15T10:35:53Z"},
		{"firstReconciled":"2026-10-15T06:16:21Z","lastReconciled":"2026-10-15T10:29:39Z"}]}}`)
	alertsHelmRelease(r, "forgejo", "forgejo", 2, "2026-10-15T10:42:27Z", "2026-10-15T10:42:47Z")
	alertsHelmRelease(r, "platform", "cert-manager", 2, "2026-10-15T10:36:15Z", "2026-10-15T10:36:28Z")
	alertsHelmRelease(r, "platform", "litellm", 4, "2026-10-15T10:36:12Z", "2026-10-15T10:42:38Z")
	alertsHelmRelease(r, "platform", "openbao", 2, "2026-10-15T10:36:12Z", "2026-10-15T10:36:13Z")
	alertsHelmRelease(r, "platform", "temporal", 2, "2026-10-15T10:36:39Z", "2026-10-15T10:42:30Z")

	clickhouse, clickhouseListed := alertsFiring("2ba7f03351bca2dd", "ClickHouse disk above 80 %", "platform", "infra", "2026-10-15T10:30:06Z", "service", "clickhouse")
	fiveXX, fiveXXListed := alertsFiring("fdd8734135148c49", "5xx rate above 5 %", factoryNamespace, codeProject, "2026-10-15T10:43:45Z", "service.name", "factoryd")
	jobFailed, jobFailedListed := alertsFiring("53cdc28c0b9dfbc8", "Job failed", "platform", "infra", "2026-10-15T10:45:09Z", "k8s.object.name", "signoz-objects-29867680")
	forgejo, forgejoListed := alertsFiring("fp-forgejo-5xx", "Forgejo 5xx rate above 5 %", "forgejo", "infra", "2026-10-15T10:48:00Z", "service", "forgejo")
	alertsDeliver(r, clickhouse, fiveXX, jobFailed, forgejo)
	if alertsInfraCard(r, "SigNoz fires the alert “ClickHouse disk above 80 %” on clickhouse\n\n").ID == "" ||
		alertsAllIssues(r) != 0 || len(r.wf.Started()) != 0 || len(alertsTasks(r)) != 1 {
		t.Fatalf("the push's first minutes: cards %+v, %d issues, started %v; want ClickHouse's card alone, from before the push",
			alertsTasks(r), alertsAllIssues(r), r.wf.Started())
	}
	for fp, window := range map[string]string{"fdd8734135148c49": "Kustomization flux-system/flux-system",
		"53cdc28c0b9dfbc8": "Kustomization flux-system/flux-system", "fp-forgejo-5xx": "HelmRelease forgejo/forgejo"} {
		if row := alertsRow(r, fp); !alertsHeld(row) || row.Detail["roll_window"] != window {
			t.Fatalf("alert %s: row %+v, want held in the window of %s", fp, row, window)
		}
	}

	alertsKustomization(r, "flux-system", "platform", `{"spec":{"interval":"10m"},
		"status":{"history":[{"firstReconciled":"2026-10-15T10:49:30Z","lastReconciled":"2026-10-15T11:00:39Z"},
		{"firstReconciled":"2026-10-15T10:35:53Z","lastReconciled":"2026-10-15T10:45:25Z"}]}}`)
	alertsHelmRelease(r, "forgejo", "forgejo-runner", 3, "2026-10-15T10:49:26Z", "2026-10-15T10:49:33Z")
	alertsHelmRelease(r, "platform", "k8s-infra", 3, "2026-10-15T10:55:20Z", "2026-10-15T10:57:46Z")
	alertsHelmRelease(r, "platform", "signoz", 3, "2026-10-15T10:49:31Z", "2026-10-15T10:50:04Z")
	r.signoz.SetAlerts(clickhouseListed, fiveXXListed, jobFailedListed, forgejoListed)
	alertsSweep(r, "2026-10-15T10:50:00Z")
	resolved := sigAlert("resolved", "fdd8734135148c49", factoryNamespace, "2026-10-15T10:43:45Z", "2026-10-15T10:50:45Z")
	resolved["labels"].(map[string]string)["service.name"] = "factoryd"
	alertsDeliver(r, resolved)
	r.signoz.SetAlerts(clickhouseListed, forgejoListed)
	alertsSweep(r, "2026-10-15T11:00:30Z")
	alertsSweep(r, "2026-10-15T11:07:45Z")
	if len(alertsTasks(r)) != 1 || alertsAllIssues(r) != 0 || len(alertsComments(r)) != 0 || len(r.wf.Started()) != 0 {
		t.Fatalf("inside the windows: %d cards, %d issues, comments %q, started %v; want ClickHouse's card alone",
			len(alertsTasks(r)), alertsAllIssues(r), alertsComments(r), r.wf.Started())
	}
	for fp, end := range map[string]string{"fdd8734135148c49": "2026-10-15T10:50:45Z", "53cdc28c0b9dfbc8": "2026-10-15T11:00:30Z"} {
		if row := alertsRow(r, fp); row.Verdict != factoryd.VerdictNoise || row.ResolvedBy != "factoryd" || row.Detail["resolved_at"] != end {
			t.Fatalf("alert %s: row %+v, want the rollout's noise, resolved at %s", fp, row, end)
		}
	}

	alertsSweep(r, "2026-10-15T11:07:46Z")
	want := "Info: The alert fired while HelmRelease forgejo/forgejo rolled out and still fires 10m0s after the rollouts settled.\n\n" +
		"SigNoz fires the alert Forgejo 5xx rate above 5 % on service forgejo in namespace forgejo of project infra.\n\n" +
		"Firing since 2026-10-15T10:48:00Z."
	card := alertsInfraCard(r, "SigNoz fires the alert “Forgejo 5xx rate above 5 %” on forgejo\n\n")
	if !strings.Contains(card.Objective, want) || len(alertsTasks(r)) != 2 || alertsAllIssues(r) != 0 || len(r.wf.Started()) != 0 {
		t.Fatalf("the last window closed: cards %+v, %d issues, started %v; want Forgejo's card filed second on the infra repository:\n%s",
			alertsTasks(r), alertsAllIssues(r), r.wf.Started(), want)
	}
}
