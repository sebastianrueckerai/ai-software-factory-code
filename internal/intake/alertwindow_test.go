package intake_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/signoztest"
)

// alertsHeld reports whether row is a firing a rollout's window held, not
// filed and not judged yet.
func alertsHeld(row factoryd.Alert) bool {
	return row.Verdict == "" && row.Detail["roll_window"] != nil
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

// alertsAllIssues counts the issues of every repository the rig holds.
func alertsAllIssues(r *alertRig) int {
	return len(alertsIssues(r, codeRepo)) + len(alertsIssues(r, demoRepo)) + len(alertsIssues(r, alertsInfraRepo))
}

// alertsDeployment stores Deployment name in the factory's namespace,
// applied by Flux at applied and its rollout complete at ready ("" for one
// still progressing).
func alertsDeployment(r *alertRig, name, applied, ready string) {
	progressing := map[string]string{"type": "Progressing", "status": "True", "reason": "ReplicaSetUpdated", "lastUpdateTime": applied}
	if ready != "" {
		progressing["reason"], progressing["lastUpdateTime"] = "NewReplicaSetAvailable", ready
	}
	b, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"managedFields": []map[string]string{
			{"manager": "kustomize-controller", "operation": "Apply", "time": applied},
			{"manager": "kube-controller-manager", "operation": "Update", "time": applied, "subresource": "status"}}},
		"spec":   map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []map[string]any{{"name": "c", "image": "git.example/sf/" + name + "@sha256:" + strings.Repeat("1", 64)}}}}},
		"status": map[string]any{"conditions": []map[string]string{progressing}},
	})
	if err != nil {
		r.t.Fatal(err)
	}
	r.api.Put("/apis/apps/v1/namespaces/"+factoryNamespace+"/deployments/"+name, string(b))
}
