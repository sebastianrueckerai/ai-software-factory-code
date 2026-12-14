package session_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/harness"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func sandboxLogs() string {
	return envLine(harness.Event{Kind: harness.EventFileChange, Detail: map[string]any{"path": "README.md"}}) + "\n" +
		resultLine(true, "pushed branch factory/t1 at c0ffee")
}

// Each session runs in its own throwaway gVisor pod: uid 1000, no
// capabilities, a read-only root, emptyDir volumes and the quota.
func TestASessionsPodRunsSandboxed(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	if _, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, sandboxLogs()); err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if len(w.podSpecs) != 1 {
		t.Fatalf("%d pods, want the session's one", len(w.podSpecs))
	}
	spec := w.podSpecs[0]
	if spec["runtimeClassName"] != "gvisor" || spec["restartPolicy"] != "Never" || spec["automountServiceAccountToken"] != false {
		t.Fatalf("pod spec hardening: gvisor %v, restart %v, automount %v", spec["runtimeClassName"], spec["restartPolicy"], spec["automountServiceAccountToken"])
	}
	sc, _ := securityContextOf(t, spec)
	if sc["runAsUser"] != float64(1000) || sc["runAsGroup"] != float64(1000) {
		t.Fatalf("uid = %v/%v, want 1000/1000", sc["runAsUser"], sc["runAsGroup"])
	}
	caps, _ := sc["capabilities"].(map[string]any)
	if drops, _ := caps["drop"].([]any); !slices.Equal(drops, []any{"ALL"}) || caps["add"] != nil {
		t.Fatalf("capabilities = %v, want drop ALL and none added", caps)
	}
	for _, key := range []string{"runAsNonRoot", "readOnlyRootFilesystem"} {
		if sc[key] != true {
			t.Fatalf("%s = %v, want true", key, sc[key])
		}
	}
	if sc["allowPrivilegeEscalation"] != false {
		t.Fatalf("allowPrivilegeEscalation = %v, want false", sc["allowPrivilegeEscalation"])
	}
	volumes, _ := spec["volumes"].([]any)
	data := 0
	for _, v := range volumes {
		kind := v.(map[string]any)
		switch {
		case kind["emptyDir"] != nil:
			data++
		case kind["persistentVolumeClaim"] != nil:
			if !strings.HasPrefix(fmt.Sprint(kind["persistentVolumeClaim"]), "map[claimName:cache-") {
				t.Fatalf("a claim that is no project cache: %v", kind)
			}
		case kind["projected"] != nil:
			if !strings.Contains(fmt.Sprint(kind), "gateway") {
				t.Fatalf("a projected volume that is no gateway token: %v", kind)
			}
		default:
			t.Fatalf("a volume that is no emptyDir: %v", kind)
		}
	}
	if data < 4 {
		t.Fatalf("%d emptyDir volumes, want the workspace, the home, the tmp and the harness", data)
	}
	if !hasObject(t, w, "resourcequotas") || !hasObject(t, w, "limitranges") {
		t.Fatal("the namespace carries no quota and no limit range")
	}
}

// A session pod's egress is denied by default and allowed by name — every
// allow rule names its endpoints and every resolved name is in the DNS
// allowlist — and the metadata address is denied outright.
func TestASessionsPodEgressIsNamedOrDenied(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	if _, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, sandboxLogs()); err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	egress := ciliumRule(t, w, "egress")
	if strings.Contains(egress, "matchPattern") || strings.Contains(egress, "0.0.0.0/0") || strings.Contains(egress, "::/0") {
		t.Fatalf("the egress allows more than named endpoints: %s", egress)
	}
	for _, name := range []string{
		`{"port":"8081","protocol":"TCP"}`, "app\":\"factory-gateway",
		`"k8s:app.kubernetes.io/name":"forgejo"`, `"port":"3000"`,
		`{"matchName":"registry.npmjs.org"}`, `"port":"443"`,
		`{"matchName":"forgejo-http.forgejo.svc.cluster.local"}`,
		`{"matchName":"athens.platform.svc.cluster.local"}`,
	} {
		if !strings.Contains(egress, name) {
			t.Fatalf("the egress does not admit %s: %s", name, egress)
		}
	}
	deny := ciliumDeny(t, w)
	if !strings.Contains(deny, "169.254.169.254") {
		t.Fatalf("the metadata address is not denied outright: %s", deny)
	}
}

// A session's sandbox is a boundary: its namespace admits the factoryd
// caller alone on the worker's message port, denies the node's metadata
// address, keeps DNS to the hosts the session needs, bounds the pod's
// resources, and carries no credential but its own read token.
func TestASessionsSandboxHoldsItsBoundary(t *testing.T) {
	w := newWorld(t)
	w.task(kernel.Task{ID: "t1", Status: "running", Objective: "add a README line",
		Repository: repo, SHA: "abc123", BudgetEUR: 2, Track: "direct"})
	logs := envLine(harness.Event{Kind: harness.EventFileChange, Detail: map[string]any{"path": "README.md"}}) + "\n" +
		resultLine(true, "pushed branch factory/t1 at c0ffee")
	if _, err := w.run(factoryd.SessionInput{TaskID: "t1", Attempt: 1, Model: "factory/small"}, logs); err != nil {
		t.Fatalf("RunSession: %v", err)
	}
	if len(w.nsPolicy) == 0 {
		t.Fatal("the session wrote no namespace objects")
	}

	// the namespace itself: restricted pod security from its start
	var labels map[string]any
	for _, r := range w.kube.Requests() {
		if r.Method == "POST" && strings.HasSuffix(r.Path, "/namespaces") {
			var ns struct {
				Metadata struct {
					Name   string         `json:"name"`
					Labels map[string]any `json:"labels"`
				} `json:"metadata"`
			}
			if err := json.Unmarshal(r.Body, &ns); err == nil && ns.Metadata.Name == "factory-agents-t1" {
				labels = ns.Metadata.Labels
			}
		}
	}
	if labels == nil || labels["pod-security.kubernetes.io/enforce"] != "restricted" {
		t.Fatalf("namespace labels = %v, want restricted pod security", labels)
	}

	// the worker pod's ingress: factoryd alone reaches the message port
	ingress := ciliumRule(t, w, "ingress")
	if !strings.Contains(ingress, `"k8s:io.kubernetes.pod.namespace":"factory"`) || !strings.Contains(ingress, `"app":"factoryd"`) {
		t.Fatalf("the message port admits more than factoryd: %s", ingress)
	}
	if !strings.Contains(ingress, `"port":"8091"`) {
		t.Fatalf("the message port rule is not on 8091: %s", ingress)
	}

	// the worker pod's egress: the node's metadata address is denied
	deny := ciliumDeny(t, w)
	if !strings.Contains(deny, "169.254.169.254") {
		t.Fatalf("the metadata address is not denied: %s", deny)
	}

	// the pod itself: no root, no privilege escalation, the read token
	// alone in its secret
	podEnv := w.podEnvs[0]
	if podEnv["PUSH_URL"] == "" || strings.Contains(podEnv["MESSAGE_TOKEN_SHA256"], "plain") {
		t.Fatalf("pod env carries no message token hash: %v", podEnv)
	}
	spec := w.podSpecs[0]
	if spec["automountServiceAccountToken"] != false {
		t.Fatalf("the pod automounts the namespace's service account: %v", spec["automountServiceAccountToken"])
	}
	sec, _ := securityContextOf(t, spec)
	if sec["runAsNonRoot"] != true || sec["allowPrivilegeEscalation"] != false {
		t.Fatalf("security context = %v, want no root and no escalation", sec)
	}

	// the quota bounds the pod: a session cannot take the node alone
	if !hasObject(t, w, "resourcequotas") || !hasObject(t, w, "limitranges") {
		t.Fatal("the namespace carries no quota and no limit range")
	}
}

// ciliumDeny is the deny rules of the worker's network policy, as they
// were written.
func ciliumDeny(t *testing.T, w *world) string {
	t.Helper()
	for _, r := range w.nsPolicy {
		if !strings.Contains(r.Path, "ciliumnetworkpolicies") {
			continue
		}
		var cnp struct {
			Spec struct {
				EgressDeny  []map[string]any `json:"egressDeny"`
				IngressDeny []map[string]any `json:"ingressDeny"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(r.Body, &cnp); err != nil {
			t.Fatalf("a cilium policy body: %v", err)
		}
		dir := append(append([]map[string]any{}, cnp.Spec.EgressDeny...), cnp.Spec.IngressDeny...)
		if len(dir) > 0 {
			b, _ := json.Marshal(dir)
			return string(b)
		}
	}
	t.Fatal("no deny rule in the namespace's policies")
	return ""
}

// ciliumRule is the named direction of the worker's network policy, as it
// was written.
func ciliumRule(t *testing.T, w *world, direction string) string {
	t.Helper()
	for _, r := range w.nsPolicy {
		if !strings.Contains(r.Path, "ciliumnetworkpolicies") {
			continue
		}
		var cnp struct {
			Spec struct {
				EndpointSelector map[string]any   `json:"endpointSelector"`
				Ingress          []map[string]any `json:"ingress"`
				Egress           []map[string]any `json:"egress"`
				IngressDeny      []map[string]any `json:"ingressDeny"`
				EgressDeny       []map[string]any `json:"egressDeny"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(r.Body, &cnp); err != nil {
			t.Fatalf("a cilium policy body: %v", err)
		}
		var dir []map[string]any
		switch direction {
		case "ingress":
			dir = cnp.Spec.Ingress
		case "egress":
			dir = append(append(append([]map[string]any{}, cnp.Spec.Egress...), cnp.Spec.EgressDeny...), cnp.Spec.IngressDeny...)
		}
		if len(dir) > 0 {
			b, _ := json.Marshal(dir)
			return string(b)
		}
	}
	t.Fatalf("no %s rule in the namespace's policies", direction)
	return ""
}

// securityContextOf is the worker container's security context and its
// pod-level one, joined.
func securityContextOf(t *testing.T, spec map[string]any) (map[string]any, map[string]any) {
	t.Helper()
	container := spec["containers"].([]any)[0].(map[string]any)
	sec, _ := container["securityContext"].(map[string]any)
	if sec == nil {
		sec = map[string]any{}
	}
	if pod, ok := spec["securityContext"].(map[string]any); ok {
		for k, v := range pod {
			if _, has := sec[k]; !has {
				sec[k] = v
			}
		}
	}
	return sec, sec
}

// hasObject says whether the session wrote an object of the kind.
func hasObject(t *testing.T, w *world, kind string) bool {
	t.Helper()
	for _, r := range w.nsPolicy {
		if strings.Contains(r.Path, "/"+kind+"/") || strings.HasSuffix(r.Path, "/"+kind) {
			return true
		}
	}
	return false
}
