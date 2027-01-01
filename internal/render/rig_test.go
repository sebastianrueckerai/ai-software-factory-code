package render_test

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render/facts"
)

func TestMain(m *testing.M) {
	path := os.Getenv("PATH")
	if err := render.Confine(); err != nil {
		panic(err)
	}
	// the tests of the real history run git themselves
	gitPath = path
	os.Exit(m.Run())
}

var gitPath string

const storeHost = "store.example"

// risk has the classes of the factory's policy and small lists of objects.
func risk() policy.Risk {
	programs := []string{"*/Deployment/*", "*/StatefulSet/*", "*/CronJob/*", "*/ClickHouseInstallation/*"}
	return policy.Risk{
		Classes: []policy.RiskClass{
			{Name: "forbidden", Outcome: policy.OutcomeForbidden},
			{Name: policy.ClassPolicy, Outcome: policy.OutcomeRequiresApproval, Human: true},
			{Name: "cluster", Outcome: policy.OutcomeRequiresApproval, SecondAudit: true},
			{Name: policy.ClassHigh, Outcome: policy.OutcomeRequiresApproval},
			{Name: policy.ClassNormal, Outcome: policy.OutcomeAuto},
		},
		Rules: []policy.RiskRule{
			{Class: policy.ClassPolicy, Paths: []string{"factory/**"}},
			{Class: policy.ClassNormal, Paths: []string{"LICENSE"}},
			{Class: policy.ClassHigh, Paths: []string{"k8s/**", "clusters/sf/**"}},
			{Class: "cluster", Paths: []string{"**"}},
		},
		Default: policy.ClassNormal,
		Objects: &policy.RiskObjects{
			Repository: "sf/infra", Root: "clusters/sf", Store: storeHost,
			Human:  []string{"platform/ConfigMap/models"},
			Base:   []string{"/Namespace/*", "flux-system/Kustomization/*", "base/Deployment/web", "base/HelmRelease/*"},
			Alerts: []string{"platform/ConfigMap/alerts"},
			Harmless: []policy.HarmlessChange{
				{Objects: programs, Fields: []string{"**/containers/*/resources/*/memory", "**/containers/*/resources/*/cpu"}, When: policy.WhenAmount},
				{Objects: []string{"*/Deployment/*", "*/StatefulSet/*"}, Fields: []string{"spec/replicas"}, When: policy.WhenCopies},
				{Objects: programs, Fields: []string{"**/containers/*/*Probe/*Seconds", "**/spec/terminationGracePeriodSeconds"}, When: policy.WhenNumber},
				{Objects: []string{"*/CronJob/*"}, Fields: []string{"spec/schedule"}, When: policy.WhenWeekly},
				{Objects: []string{"*/CronJob/*"}, Fields: []string{"spec/jobTemplate/spec/backoffLimit", "spec/*JobsHistoryLimit"}, When: policy.WhenNumber},
				{Objects: []string{"*/HelmRelease/*"}, Fields: []string{"spec/interval"}, When: policy.WhenDuration},
				{Objects: []string{"platform/ConfigMap/alerts"}, Fields: []string{"data/*"}, When: policy.WhenNew},
			},
		},
	}
}

const fluxParts = `apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: {name: flux-system, namespace: flux-system}
spec: {url: "https://store.example/sf/infra.git"}
---
apiVersion: source.toolkit.fluxcd.io/v1
kind: GitRepository
metadata: {name: code, namespace: flux-system}
spec: {url: "https://store.example/sf/code"}
---
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: {name: flux-system, namespace: flux-system}
spec: {path: ./clusters/sf, interval: 10m, prune: true, sourceRef: {kind: GitRepository, name: flux-system}}
---
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: {name: code, namespace: flux-system}
spec: {path: ./k8s, interval: 10m, prune: true, sourceRef: {kind: GitRepository, name: code}}
---
apiVersion: kustomize.toolkit.fluxcd.io/v1
kind: Kustomization
metadata: {name: platform, namespace: flux-system}
spec: {path: ./k8s/platform, interval: 10m, prune: true, sourceRef: {kind: GitRepository, name: flux-system}}
`

const program = `apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: platform}
spec:
  replicas: 2
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      serviceAccountName: web
      terminationGracePeriodSeconds: 30
      containers:
        - name: web
          image: store.example/web:1
          args: [--serve, --peer=https://peer.example]
          env:
            - {name: MODE, value: fast}
            - {name: UPSTREAM, value: "https://api.example/v1"}
            - {name: TOKEN, valueFrom: {secretKeyRef: {name: web, key: token}}}
          readinessProbe: {httpGet: {path: /ready, port: 8080}, periodSeconds: 10}
          resources: {requests: {cpu: 50m, memory: 128Mi}, limits: {memory: 1Gi}}
          securityContext: {readOnlyRootFilesystem: true, capabilities: {drop: [ALL]}}
          volumeMounts: [{name: tmp, mountPath: /tmp}]
      volumes: [{name: tmp, emptyDir: {}}]
`

const job = `apiVersion: batch/v1
kind: CronJob
metadata: {name: sweep, namespace: platform}
spec:
  schedule: "15 3 * * *"
  failedJobsHistoryLimit: 3
  jobTemplate:
    spec:
      backoffLimit: 0
      activeDeadlineSeconds: 300
      template:
        spec:
          restartPolicy: Never
          containers:
            - {name: sweep, image: "store.example/sweep:1", command: [sh, /s/sweep.sh]}
          volumes: [{name: s, configMap: {name: sweep-script}}]
`

const rules = `apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata: {name: web, namespace: platform}
rules:
  - {apiGroups: [""], resources: [configmaps], verbs: [get]}
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata: {name: web, namespace: platform}
roleRef: {apiGroup: rbac.authorization.k8s.io, kind: Role, name: web}
subjects: [{kind: ServiceAccount, name: web, namespace: platform}]
---
apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: web, namespace: platform}
spec: {podSelector: {matchLabels: {app: web}}, policyTypes: [Egress], egress: [{ports: [{port: 443}]}]}
---
apiVersion: v1
kind: Service
metadata: {name: web, namespace: platform}
spec: {type: ClusterIP, selector: {app: web}, ports: [{name: http, port: 80}]}
---
apiVersion: node.k8s.io/v1
kind: RuntimeClass
metadata: {name: gvisor}
handler: runsc
---
apiVersion: v1
kind: Secret
metadata: {name: web, namespace: platform}
stringData: {token: first}
---
apiVersion: v1
kind: PersistentVolumeClaim
metadata: {name: cache, namespace: platform}
spec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 10Gi}}}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: models, namespace: platform}
data: {config.yaml: "model: small\n"}
---
apiVersion: v1
kind: ConfigMap
metadata: {name: settings, namespace: platform}
data: {config.yaml: "url: https://a.example\nlevel: 1\n"}
`

// files is a tree with one object of each sort.
func files() map[string]string {
	disk := strings.NewReplacer("name: web", "name: store", "emptyDir: {}", "persistentVolumeClaim: {claimName: cache}").Replace(program)
	base := strings.ReplaceAll(program, "namespace: platform", "namespace: base")
	return map[string]string{
		"clusters/sf/kustomization.yaml": "resources: [flux.yaml]\n",
		"clusters/sf/flux.yaml":          fluxParts,
		"k8s/platform/kustomization.yaml": "resources: [namespace.yaml, web.yaml, store.yaml, job.yaml, rules.yaml, base]\n" +
			"configMapGenerator:\n" +
			"  - {name: sweep-script, namespace: platform, files: [sweep.sh]}\n" +
			"  - {name: alerts, namespace: platform, files: [disk.json, node.json]}\n",
		"k8s/platform/namespace.yaml":          "apiVersion: v1\nkind: Namespace\nmetadata: {name: platform, labels: {guard: \"on\"}}\n",
		"k8s/platform/web.yaml":                program,
		"k8s/platform/store.yaml":              disk,
		"k8s/platform/job.yaml":                job,
		"k8s/platform/rules.yaml":              rules,
		"k8s/platform/sweep.sh":                "echo one\n",
		"k8s/platform/disk.json":               `{"alert": "disk", "over": 80}`,
		"k8s/platform/node.json":               `{"alert": "node", "over": 1}`,
		"k8s/platform/base/kustomization.yaml": "resources: [web.yaml]\n",
		"k8s/platform/base/web.yaml":           base,
		"README.md":                            "read me\n",
		"LICENSE":                              "free\n",
		"factory/policy.yaml":                  "version: 1\n",
	}
}

func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// edit is files() with old replaced by now in file.
func edit(t *testing.T, file, old, now string) map[string]string {
	t.Helper()
	out := files()
	if strings.Count(out[file], old) != 1 {
		t.Fatalf("%s holds %q %d times, want once", file, old, strings.Count(out[file], old))
	}
	out[file] = strings.Replace(out[file], old, now, 1)
	return out
}

func sorted(t *testing.T, before, after map[string]string, store *render.Store) ([]facts.Fact, error) {
	t.Helper()
	return render.Sort(risk(), write(t, before), write(t, after), store)
}

// same compares facts without regard to their order.
func same(t *testing.T, got, want []facts.Fact) {
	t.Helper()
	lines := func(fs []facts.Fact) []string {
		set := map[string]int{}
		for _, f := range fs {
			line := f.String()
			if f.Human {
				line += " [human]"
			}
			set[line]++
		}
		return slices.Sorted(maps.Keys(set))
	}
	if g, w := lines(got), lines(want); !slices.Equal(g, w) {
		t.Errorf("facts:\n  %s\nwant:\n  %s", strings.Join(g, "\n  "), strings.Join(w, "\n  "))
	}
}
