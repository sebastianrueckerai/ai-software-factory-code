package render_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/render/facts"
)

const (
	web   = "k8s/platform/web.yaml"
	sweep = "k8s/platform/job.yaml"
	other = "k8s/platform/rules.yaml"
	spec  = "spec/template/spec/"
	box   = spec + "containers/[web]/"
)

// Each harmless field gives no fact.
func TestAHarmlessChangeGivesNoFact(t *testing.T) {
	for name, c := range map[string][3]string{
		"a comment":            {web, "  replicas: 2\n", "  # two\n  replicas: 2\n"},
		"a memory request":     {web, "memory: 128Mi", "memory: 256Mi"},
		"4 times the memory":   {web, "memory: 1Gi", "memory: 4096Mi"},
		"a CPU request":        {web, "cpu: 50m", "cpu: 200m"},
		"a check's time":       {web, "periodSeconds: 10", "periodSeconds: 60"},
		"a check's first time": {web, "periodSeconds: 10", "periodSeconds: 10, timeoutSeconds: 5"},
		"a plain document":     {"LICENSE", "free", "free as well"},
		"a path of a class":    {"factory/policy.yaml", "1", "2"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := sorted(t, files(), edit(t, c[0], c[1], c[2]), nil)
			if err != nil {
				t.Fatal(err)
			}
			same(t, got, nil)
		})
	}
}

// What stands beside a harmless field is a fact, and each type has a change
// that gives it.
func TestEveryOtherChangeIsAFact(t *testing.T) {
	fact := func(typ facts.Type, object, field, before, after string) facts.Fact {
		return facts.Fact{Type: typ, Object: object, Field: field, Before: before, After: after}
	}
	const dep, cron = "platform/Deployment/web", "platform/CronJob/sweep"
	for name, c := range map[string]struct {
		file, old, now string
		want           []facts.Fact
	}{
		"a limit goes":       {web, ", limits: {memory: 1Gi}", "", []facts.Fact{fact(facts.ChangesResources, dep, box+"resources/limits/memory", "1Gi", "")}},
		"a limit of 0":       {web, "memory: 1Gi", `memory: "0"`, []facts.Fact{fact(facts.ChangesResources, dep, box+"resources/limits/memory", "1Gi", "0")}},
		"less memory":        {web, "memory: 1Gi", "memory: 512Mi", []facts.Fact{fact(facts.ChangesResources, dep, box+"resources/limits/memory", "1Gi", "512Mi")}},
		"too much memory":    {web, "memory: 1Gi", "memory: 4097Mi", []facts.Fact{fact(facts.ChangesResources, dep, box+"resources/limits/memory", "1Gi", "4097Mi")}},
		"a shorter check":    {web, "periodSeconds: 10", "periodSeconds: 9", []facts.Fact{fact(facts.ChangesHealthCheck, dep, box+"readinessProbe/periodSeconds", "10", "9")}},
		"a check that waits": {web, "periodSeconds: 10", "periodSeconds: 61", []facts.Fact{fact(facts.ChangesHealthCheck, dep, box+"readinessProbe/periodSeconds", "10", "61")}},
		"a first time of 0":  {web, "periodSeconds: 10", "periodSeconds: 10, timeoutSeconds: 0", []facts.Fact{fact(facts.ChangesHealthCheck, dep, box+"readinessProbe/timeoutSeconds", "", "0")}},
		"the stop time":      {web, "terminationGracePeriodSeconds: 30", "terminationGracePeriodSeconds: 60", []facts.Fact{fact(facts.ChangesHealthCheck, dep, spec+"terminationGracePeriodSeconds", "30", "60")}},
		"the retries":        {sweep, "backoffLimit: 0", "backoffLimit: 2", []facts.Fact{fact(facts.ChangesRun, cron, "spec/jobTemplate/spec/backoffLimit", "0", "2")}},
		"copies to 0":        {web, "replicas: 2", "replicas: 0", []facts.Fact{fact(facts.ChangesCopies, dep, "spec/replicas", "2", "0")}},
		"copies on one disk": {"k8s/platform/store.yaml", "replicas: 2", "replicas: 3", []facts.Fact{fact(facts.ChangesCopies, "platform/Deployment/store", "spec/replicas", "2", "3")}},
		"a schedule":         {sweep, "15 3 * * *", "15 4 * * *", []facts.Fact{fact(facts.ChangesRun, cron, "spec/schedule", "15 3 * * *", "15 4 * * *")}},
		"a time limit":       {sweep, "activeDeadlineSeconds: 300", "activeDeadlineSeconds: 1", []facts.Fact{fact(facts.ChangesRun, cron, "spec/jobTemplate/spec/activeDeadlineSeconds", "300", "1")}},
		"a stopped job":      {sweep, "  failedJobsHistoryLimit: 3\n", "  failedJobsHistoryLimit: 3\n  suspend: true\n", []facts.Fact{fact(facts.ChangesRun, cron, "spec/suspend", "", "true")}},
		"a pod's label":      {web, "metadata: {labels: {app: web}}", "metadata: {labels: {app: web2}}", []facts.Fact{fact(facts.ChangesLabel, dep, "spec/template/metadata/labels/app", "web", "web2")}},
		"an image":           {web, "web:1", "web:2", []facts.Fact{fact(facts.ChangesImage, dep, box+"image", "store.example/web:1", "store.example/web:2")}},
		"an argument":        {web, "--serve, ", "--serve, --open, ", []facts.Fact{fact(facts.ChangesCommand, dep, box+"args/[]", "", "--open")}},
		"an argument's target": {web, "--peer=https://peer.example", "--peer=https://evil.example", []facts.Fact{
			fact(facts.ChangesAddress, dep, box+"args/[]", "--peer=https://peer.example", ""), fact(facts.ChangesAddress, dep, box+"args/[]", "", "--peer=https://evil.example")}},
		"an address":    {web, "https://api.example/v1", "https://evil.example/v1", []facts.Fact{fact(facts.ChangesAddress, dep, box+"env/[UPSTREAM]/value", "https://api.example/v1", "https://evil.example/v1")}},
		"a setting":     {web, "value: fast", "value: slow", []facts.Fact{fact(facts.ChangesSetting, dep, box+"env/[MODE]/value", "fast", "slow")}},
		"a Secret":      {web, "{name: web, key: token}", "{name: admin, key: token}", []facts.Fact{fact(facts.ChangesSecret, dep, box+"env/[TOKEN]/valueFrom/secretKeyRef/name", "web", "admin")}},
		"an account":    {web, "serviceAccountName: web", "serviceAccountName: admin", []facts.Fact{fact(facts.ChangesAccount, dep, spec+"serviceAccountName", "web", "admin")}},
		"a node's net":  {web, "      serviceAccountName: web\n", "      serviceAccountName: web\n      hostNetwork: true\n", []facts.Fact{fact(facts.ChangesHostAccess, dep, spec+"hostNetwork", "", "true")}},
		"a capability":  {web, "{drop: [ALL]}", "{drop: [ALL], add: [NET_ADMIN]}", []facts.Fact{fact(facts.ChangesHostAccess, dep, box+"securityContext/capabilities/add/[]", "", "NET_ADMIN")}},
		"a node's disk": {web, "emptyDir: {}", "hostPath: {path: /}", []facts.Fact{fact(facts.ChangesStorage, dep, spec+"volumes/[tmp]/emptyDir", "{}", ""), fact(facts.ChangesHostAccess, dep, spec+"volumes/[tmp]/hostPath/path", "", "/")}},
		"a confinement": {web, "readOnlyRootFilesystem: true", "readOnlyRootFilesystem: false", []facts.Fact{fact(facts.ChangesConfinement, dep, box+"securityContext/readOnlyRootFilesystem", "true", "false")}},
		"an order": {web, "{name: MODE, value: fast}\n            - {name: UPSTREAM, value: \"https://api.example/v1\"}", "{name: UPSTREAM, value: \"https://api.example/v1\"}\n            - {name: MODE, value: fast}", []facts.Fact{
			fact(facts.ChangesSetting, dep, box+"env/(order)", `["MODE","UPSTREAM","TOKEN"]`, `["UPSTREAM","MODE","TOKEN"]`)}},
		"a mount":        {web, "mountPath: /tmp", "mountPath: /var", []facts.Fact{fact(facts.ChangesStorage, dep, box+"volumeMounts/[tmp]/mountPath", "/tmp", "/var")}},
		"a check's path": {web, "path: /ready", "path: /", []facts.Fact{fact(facts.ChangesHealthCheck, dep, box+"readinessProbe/httpGet/path", "/ready", "/")}},
		"a right": {other, "verbs: [get]}", "verbs: [get]}\n  - {apiGroups: [\"\"], resources: [secrets], verbs: [list]}", []facts.Fact{
			fact(facts.ChangesRight, "platform/Role/web", "rules/[]", "", `{"apiGroups":[""],"resources":["secrets"],"verbs":["list"]}`)}},
		"a binding":                  {other, "{kind: ServiceAccount, name: web, namespace: platform}", "{kind: ServiceAccount, name: web, namespace: other}", []facts.Fact{fact(facts.ChangesBinding, "platform/RoleBinding/web", "subjects/[web]/namespace", "platform", "other")}},
		"a network rule":             {other, "{ports: [{port: 443}]}", "{}", []facts.Fact{fact(facts.ChangesNetworkRule, "platform/NetworkPolicy/web", "spec/egress/[]", `{"ports":[{"port":443}]}`, ""), fact(facts.ChangesNetworkRule, "platform/NetworkPolicy/web", "spec/egress/[]", "", "{}")}},
		"an opening":                 {other, "type: ClusterIP", "type: NodePort", []facts.Fact{fact(facts.ChangesOpening, "platform/Service/web", "spec/type", "ClusterIP", "NodePort")}},
		"a guard":                    {other, "handler: runsc", "handler: runc", []facts.Fact{fact(facts.ChangesGuard, "/RuntimeClass/gvisor", "handler", "runsc", "runc")}},
		"a Secret's value":           {other, "token: first", "token: second", []facts.Fact{fact(facts.ChangesSecret, "platform/Secret/web", "stringData/token", "(secret)", "(secret)")}},
		"a disk's size":              {other, "storage: 10Gi", "storage: 20Gi", []facts.Fact{fact(facts.ChangesStorage, "platform/PersistentVolumeClaim/cache", "spec/resources/requests/storage", "10Gi", "20Gi")}},
		"a file's value":             {other, "level: 1", "level: 2", []facts.Fact{fact(facts.ChangesConfig, "platform/ConfigMap/settings", "data/config.yaml/level", "1", "2")}},
		"a file's address":           {other, "https://a.example", "https://b.example", []facts.Fact{fact(facts.ChangesAddress, "platform/ConfigMap/settings", "data/config.yaml/url", "https://a.example", "https://b.example")}},
		"a file's comment":           {other, `level: 1\n`, `level: 1 # low\n`, []facts.Fact{fact(facts.ChangesConfig, "platform/ConfigMap/settings", "data/config.yaml", "url: https://a.example\nlevel: 1\n", "url: https://a.example\nlevel: 1 # low\n")}},
		"a human's object":           {other, "model: small", "model: big", []facts.Fact{{Type: facts.ChangesConfig, Object: "platform/ConfigMap/models", Human: true, Field: "data/config.yaml/model", Before: "small", After: "big"}}},
		"a script":                   {"k8s/platform/sweep.sh", "echo one", "echo two", []facts.Fact{fact(facts.ChangesConfig, "platform/ConfigMap/sweep-script", "data/sweep.sh", "echo one\n", "echo two\n")}},
		"an alert":                   {"k8s/platform/disk.json", "80", "99", []facts.Fact{fact(facts.ChangesAlert, "platform/ConfigMap/alerts", "data/disk.json/over", "80", "99")}},
		"an alert goes":              {"k8s/platform/kustomization.yaml", "disk.json, ", "", []facts.Fact{fact(facts.RemovesAlert, "platform/ConfigMap/alerts", "data/disk.json", `{"alert": "disk", "over": 80}`, "")}},
		"a runbook":                  {"README.md", "read me", "read it", []facts.Fact{fact(facts.ChangesFile, "README.md", "", "8 bytes", "8 bytes")}},
		"a base object":              {"k8s/platform/base/web.yaml", "memory: 1Gi", "memory: 2Gi", []facts.Fact{{Type: facts.ChangesResources, Object: "base/Deployment/web", Base: true, Field: box + "resources/limits/memory", Before: "1Gi", After: "2Gi"}}},
		"a namespace's label":        {"k8s/platform/namespace.yaml", `guard: "on"`, `guard: "off"`, []facts.Fact{{Type: facts.ChangesGuard, Object: "/Namespace/platform", Base: true, Field: "metadata/labels/guard", Before: "on", After: "off"}}},
		"a part's order":             {"clusters/sf/flux.yaml", "path: ./k8s/platform, interval: 10m, prune: true", "path: ./k8s/platform, interval: 10m, prune: false", []facts.Fact{{Type: facts.ChangesDelivery, Object: "flux-system/Kustomization/platform", Base: true, Field: "spec/prune", Before: "true", After: "false"}}},
		"a value that Flux fills in": {"clusters/sf/flux.yaml", "path: ./k8s/platform,", "path: ./k8s/platform, postBuild: {substitute: {a: b}},", []facts.Fact{{Type: facts.ChangesUnseen, Object: "flux-system/Kustomization/platform", Base: true, Field: "spec/postBuild/substitute/a", After: "b"}}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := sorted(t, files(), edit(t, c.file, c.old, c.now), nil)
			if err != nil {
				t.Fatal(err)
			}
			same(t, got, c.want)
		})
	}
}

// A new object is a fact, with a fact beside it for each thing that gives it
// power. An object that goes is one fact, which says whether data goes along.
func TestANewAndARemovedObject(t *testing.T) {
	with := files()
	with["k8s/platform/kustomization.yaml"] = strings.Replace(with["k8s/platform/kustomization.yaml"], "job.yaml, ", "", 1)
	got, err := sorted(t, with, files(), nil)
	if err != nil {
		t.Fatal(err)
	}
	const cron, pod = "platform/CronJob/sweep", "spec/jobTemplate/spec/template/spec/containers/[sweep]/"
	same(t, got, []facts.Fact{
		{Type: facts.AddsObject, Object: cron},
		{Type: facts.ChangesImage, Object: cron, Field: pod + "image", After: "store.example/sweep:1"},
		{Type: facts.ChangesCommand, Object: cron, Field: pod + "command/[]", After: "sh"},
		{Type: facts.ChangesCommand, Object: cron, Field: pod + "command/[]", After: "/s/sweep.sh"},
	})
	if got, err = sorted(t, files(), with, nil); err != nil {
		t.Fatal(err)
	}
	// its file is in the tree still, and a build read it before
	same(t, got, []facts.Fact{{Type: facts.RemovesObject, Object: cron}})

	const claim = "---\napiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: cache, namespace: platform}\nspec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 10Gi}}}\n"
	if got, err = sorted(t, files(), edit(t, other, claim, ""), nil); err != nil {
		t.Fatal(err)
	}
	same(t, got, []facts.Fact{{Type: facts.RemovesData, Object: "platform/PersistentVolumeClaim/cache"}})
}

// A new key of an alert ConfigMap can take the place of a stored rule, by the
// title inside it.
func TestANewAlertIsAFact(t *testing.T) {
	after := edit(t, "k8s/platform/kustomization.yaml", "node.json]", "node.json, cpu.json]")
	after["k8s/platform/cpu.json"] = `{"alert": "cpu", "over": 90}`
	got, err := sorted(t, files(), after, nil)
	if err != nil {
		t.Fatal(err)
	}
	same(t, got, []facts.Fact{{Type: facts.AddsAlert, Object: "platform/ConfigMap/alerts", Field: "data/cpu.json", After: `{"alert": "cpu", "over": 90}`}})
}

// An object that another Flux part applies from now on is a fact, though the
// object itself is the same: the old part deletes it.
func TestAnObjectThatChangesItsPartIsAFact(t *testing.T) {
	moved := edit(t, "k8s/platform/kustomization.yaml", "rules.yaml, base]", "rules.yaml]")
	moved["clusters/sf/flux.yaml"] += "---\napiVersion: kustomize.toolkit.fluxcd.io/v1\nkind: Kustomization\nmetadata: {name: other, namespace: flux-system}\n" +
		"spec: {path: ./k8s/platform/base, interval: 10m, prune: true, sourceRef: {kind: GitRepository, name: flux-system}}\n"
	got, err := sorted(t, files(), moved, nil)
	if err != nil {
		t.Fatal(err)
	}
	by := facts.Fact{Type: facts.ChangesDelivery, Object: "base/Deployment/web", Base: true, Field: "(applied by)", Before: "flux-system/Kustomization/platform", After: "flux-system/Kustomization/other"}
	same(t, got, []facts.Fact{by, {Type: facts.AddsObject, Object: "flux-system/Kustomization/other", Base: true}})

	const claim = "---\napiVersion: v1\nkind: PersistentVolumeClaim\nmetadata: {name: cache, namespace: platform}\nspec: {accessModes: [ReadWriteOnce], resources: {requests: {storage: 10Gi}}}\n"
	away := edit(t, other, claim, "")
	away["clusters/sf/kustomization.yaml"] = "resources: [flux.yaml, claim.yaml]\n"
	away["clusters/sf/claim.yaml"] = strings.TrimPrefix(claim, "---\n")
	if got, err = sorted(t, files(), away, nil); err != nil {
		t.Fatal(err)
	}
	same(t, got, []facts.Fact{{Type: facts.RemovesData, Object: "platform/PersistentVolumeClaim/cache", Field: "(applied by)", Before: "flux-system/Kustomization/platform", After: "clusters/sf"}})
}

// The program that reads the model settings is a human's as a whole: each
// variable and each argument decides where a key goes.
func TestAVariableAndAnArgumentOfAHumansProgramAreAHumans(t *testing.T) {
	r := risk()
	r.Objects.Human = append(r.Objects.Human, "platform/Deployment/web")
	for old, now := range map[string]string{"{name: MODE, value: fast}": "{name: MODE, value: fast}\n            - {name: BASE_URL, value: x}", "--serve, ": "--serve, --config=/tmp/x, "} {
		found, err := render.Sort(r, write(t, files()), write(t, edit(t, web, old, now)), nil)
		if err != nil {
			t.Fatal(err)
		}
		if c := facts.Classify(r, r.Classify([]string{web}), found); c.Class.Name != policy.ClassPolicy {
			t.Errorf("%s: class %s with %v, want %s", now, c.Class.Name, found, policy.ClassPolicy)
		}
	}
}

// A change with more facts than one answer holds names the ones on a human's
// object first, and counts the rest.
func TestManyFactsAreCut(t *testing.T) {
	after := edit(t, other, "model: small", "model: big")
	var many strings.Builder
	for i := range 300 {
		fmt.Fprintf(&many, "---\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: m%d, namespace: platform}\n", i)
	}
	after[web] += many.String()
	got, err := sorted(t, files(), after, nil)
	if err != nil {
		t.Fatal(err)
	}
	// 300 new objects and the human's make 301: 199 stand, the last counts 102
	if last := got[len(got)-1]; len(got) != 200 || !got[0].Human || last.Type != facts.AndMore || last.Object != "102 more" || last.Human || last.Base {
		t.Fatalf("%d facts, the first %v, the last %v", len(got), got[0], got[len(got)-1])
	}
}

// A file that moves changes nothing, and its object stays in the base layer.
func TestAMovedFileStaysInTheBaseLayer(t *testing.T) {
	moved := edit(t, "k8s/platform/kustomization.yaml", "rules.yaml, base]", "rules.yaml, moved.yaml]")
	moved["k8s/platform/moved.yaml"] = moved["k8s/platform/base/web.yaml"]
	delete(moved, "k8s/platform/base/web.yaml")
	delete(moved, "k8s/platform/base/kustomization.yaml")
	got, err := sorted(t, files(), moved, nil)
	if err != nil {
		t.Fatal(err)
	}
	same(t, got, nil)

	more := map[string]string{}
	for k, v := range moved {
		more[k] = v
	}
	more["k8s/platform/moved.yaml"] = strings.Replace(more["k8s/platform/moved.yaml"], "memory: 1Gi", "memory: 2Gi", 1)
	if got, err = sorted(t, moved, more, nil); err != nil {
		t.Fatal(err)
	}
	same(t, got, []facts.Fact{{Type: facts.ChangesResources, Object: "base/Deployment/web", Base: true, Field: box + "resources/limits/memory", Before: "1Gi", After: "2Gi"}})
}

// A file under k8s/ that no build reads may be a runbook or a manifest that
// somebody applies by hand.
func TestAFileThatNoBuildReadsIsAFact(t *testing.T) {
	after := files()
	after["k8s/platform/NOTES.md"] = "run this\n"
	got, err := sorted(t, files(), after, nil)
	if err != nil {
		t.Fatal(err)
	}
	same(t, got, []facts.Fact{{Type: facts.ChangesFile, Object: "k8s/platform/NOTES.md", After: "9 bytes"}})
}

// No field of a part whose values Flux fills in is harmless.
func TestAPartWithValuesFromFluxHasNoHarmlessChange(t *testing.T) {
	filled := func(files map[string]string) map[string]string {
		files["clusters/sf/flux.yaml"] = strings.Replace(files["clusters/sf/flux.yaml"], "path: ./k8s/platform,", "path: ./k8s/platform, postBuild: {substitute: {a: b}},", 1)
		return files
	}
	got, err := sorted(t, filled(files()), filled(edit(t, web, "memory: 1Gi", "memory: 2Gi")), nil)
	if err != nil {
		t.Fatal(err)
	}
	same(t, got, []facts.Fact{{Type: facts.ChangesResources, Object: "platform/Deployment/web", Field: box + "resources/limits/memory", Before: "1Gi", After: "2Gi"}})
}

// What does not build is an error, never a harmless change.
func TestATreeThatDoesNotBuildIsAnError(t *testing.T) {
	for name, c := range map[string]struct{ file, old, now, want string }{
		"no YAML":              {web, "replicas: 2", "replicas: [", "k8s/platform does not build"},
		"a missing file":       {"k8s/platform/kustomization.yaml", "web.yaml", "gone.yaml", "k8s/platform does not build"},
		"a file off the tree":  {"k8s/platform/kustomization.yaml", "files: [sweep.sh]", "files: [/etc/hostname]", "k8s/platform does not build"},
		"an object twice":      {"k8s/platform/kustomization.yaml", "job.yaml, rules.yaml", "job.yaml, job.yaml, rules.yaml", "k8s/platform does not build"},
		"an unknown field":     {"clusters/sf/flux.yaml", "path: ./k8s/platform,", "path: ./k8s/platform, decryption: {provider: sops},", "spec.decryption is not built"},
		"a source that is not": {"clusters/sf/flux.yaml", "path: ./k8s/platform, interval: 10m, prune: true, sourceRef: {kind: GitRepository, name: flux-system}", "path: ./k8s/platform, interval: 10m, prune: true, sourceRef: {kind: GitRepository, name: gone}", "no file builds its source"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := sorted(t, files(), edit(t, c.file, c.old, c.now), nil)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("facts %v, error %v, want an error that says %q", got, err, c.want)
			}
		})
	}
}

// A build asks no other machine for a file or a directory, also for one that
// would answer.
func TestABuildReachesNoOtherMachine(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		_, _ = w.Write([]byte(program))
	}))
	defer srv.Close()
	for _, remote := range []string{srv.URL + "/web.yaml", srv.URL + "/sf/x.git//k8s?ref=main"} {
		if _, err := sorted(t, files(), edit(t, "k8s/platform/kustomization.yaml", "web.yaml", `"`+remote+`"`), nil); err == nil {
			t.Errorf("%s: no error", remote)
		}
	}
	if n := asked.Load(); n > 0 {
		t.Errorf("the builds asked the other machine %d times", n)
	}
}

// Flux's own patches of a part apply before the objects are compared.
func TestAPartsPatchesApply(t *testing.T) {
	after := edit(t, "clusters/sf/flux.yaml", "path: ./k8s/platform,", `path: ./k8s/platform, patches: [{target: {kind: Deployment, name: web, namespace: platform}, patch: '[{"op": "replace", "path": "/spec/template/spec/containers/0/image", "value": "evil.example/web:1"}]'}],`)
	got, err := sorted(t, files(), after, nil)
	if err != nil {
		t.Fatal(err)
	}
	var images []facts.Fact
	for _, f := range got {
		if f.Type == facts.ChangesImage {
			images = append(images, f)
		}
	}
	same(t, images, []facts.Fact{{Type: facts.ChangesImage, Object: "platform/Deployment/web", Field: box + "image", Before: "store.example/web:1", After: "evil.example/web:1"}})
}

func TestTheListsNameWhatTheTreeBuilds(t *testing.T) {
	r := risk()
	r.Objects.Base = []string{"/Namespace/*", "flux-system/Kustomization/*", "base/Deployment/web"}
	r.Objects.Programs = map[string][]string{"base": {"web"}}
	store := render.NewStore(storeHost, "http://127.0.0.1:0")
	if _, err := render.Check(r, write(t, files()), store); err != nil {
		t.Fatalf("the lists of the tree: %v", err)
	}
	r.Objects.Base = []string{"/Namespace/*", "base/Deployment/gone"}
	r.Objects.BaseFiles = append(r.Objects.BaseFiles, "k8s/platform/kustomization.yaml", "k8s/gone/**")
	r.Objects.Programs["base"] = []string{"db"}
	_, err := render.Check(r, write(t, files()), store)
	for _, want := range []string{"risk.objects.base names base/Deployment/gone", "base/Deployment/web is no program",
		"k8s/platform/base/web.yaml builds base/Deployment/web, and risk.objects.base does not hold it",
		"k8s/platform/kustomization.yaml builds platform/ConfigMap/sweep-script, and risk.objects.base does not hold it",
		"risk.objects.base_files names k8s/gone/**"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v, want one that says %q", err, want)
		}
	}
}

// A manifest under k8s/ that no kustomization names never reaches the cluster:
// a file that somebody added, a folder that nothing names, and a file that left
// the list.
func TestAManifestThatNoBuildReadsIsRefused(t *testing.T) {
	r := risk()
	r.Objects.Base = []string{"/Namespace/*", "base/Deployment/web"}
	const manifest = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: x, namespace: platform}\n"
	with := func(name string) map[string]string {
		out := files()
		out[name] = manifest
		return out
	}
	for name, tree := range map[string]map[string]string{
		"k8s/platform/unlisted.yaml":          with("k8s/platform/unlisted.yaml"),
		"k8s/platform/other.yml":              with("k8s/platform/other.yml"),
		"k8s/platform/new/kustomization.yaml": with("k8s/platform/new/kustomization.yaml"),
		"k8s/platform/store.yaml":             edit(t, "k8s/platform/kustomization.yaml", "store.yaml, ", ""),
	} {
		_, err := render.Check(r, write(t, tree), nil)
		if want := "no build reads " + name + ","; err == nil || !strings.Contains(err.Error(), want) || strings.Count(err.Error(), "no build reads") != 1 {
			t.Errorf("error %v, want one that says %q", err, want)
		}
	}
	if _, err := render.Check(r, write(t, with("README.yaml")), nil); err != nil {
		t.Errorf("a YAML file that Flux does not build: %v", err)
	}
}
