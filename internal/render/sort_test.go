package render_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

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
		"a memory limit":       {web, "memory: 1Gi", "memory: 512Mi"},
		"a CPU request":        {web, "cpu: 50m", "cpu: 1"},
		"fewer copies":         {web, "replicas: 2", "replicas: 1"},
		"a check's time":       {web, "periodSeconds: 10", "periodSeconds: 20"},
		"a check's first time": {web, "periodSeconds: 10", "periodSeconds: 10, timeoutSeconds: 5"},
		"the stop time":        {web, "terminationGracePeriodSeconds: 30", "terminationGracePeriodSeconds: 60"},
		"a schedule":           {sweep, "15 3 * * *", "15 3 * * 1"},
		"the retries":          {sweep, "backoffLimit: 0", "backoffLimit: 2"},
		"the kept runs":        {sweep, "failedJobsHistoryLimit: 3", "failedJobsHistoryLimit: 1"},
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
		"copies to 0":        {web, "replicas: 2", "replicas: 0", []facts.Fact{fact(facts.ChangesCopies, dep, "spec/replicas", "2", "0")}},
		"copies on one disk": {"k8s/platform/store.yaml", "replicas: 2", "replicas: 3", []facts.Fact{fact(facts.ChangesCopies, "platform/Deployment/store", "spec/replicas", "2", "3")}},
		"a yearly schedule":  {sweep, "15 3 * * *", "15 3 1 1 *", []facts.Fact{fact(facts.ChangesRun, cron, "spec/schedule", "15 3 * * *", "15 3 1 1 *")}},
		"no such day":        {sweep, "15 3 * * *", "15 3 31 2 *", []facts.Fact{fact(facts.ChangesRun, cron, "spec/schedule", "15 3 * * *", "15 3 31 2 *")}},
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

func TestANewAlertIsHarmless(t *testing.T) {
	after := edit(t, "k8s/platform/kustomization.yaml", "node.json]", "node.json, cpu.json]")
	after["k8s/platform/cpu.json"] = `{"alert": "cpu", "over": 90}`
	got, err := sorted(t, files(), after, nil)
	if err != nil {
		t.Fatal(err)
	}
	same(t, got, nil)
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
	r.Objects.Base = []string{"/Namespace/*", "base/Deployment/web"}
	r.Objects.Programs = map[string][]string{"base": {"web"}}
	store := render.NewStore(storeHost, "http://127.0.0.1:0")
	if _, err := render.Check(r, write(t, files()), store); err != nil {
		t.Fatalf("the lists of the tree: %v", err)
	}
	r.Objects.Base = append(r.Objects.Base, "base/Deployment/gone")
	r.Objects.Programs["base"] = []string{"db"}
	_, err := render.Check(r, write(t, files()), store)
	for _, want := range []string{"risk.objects.base names base/Deployment/gone", "base/Deployment/web is no program"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error %v, want one that says %q", err, want)
		}
	}
}
