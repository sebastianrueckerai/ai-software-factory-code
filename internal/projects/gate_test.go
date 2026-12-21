package projects_test

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// gateNS is demo-app's gate namespace.
const gateNS = "factory-agents-gate-demo-app"

// gatePodSpec is the pod spec of demo-app's gate: the program gate on the
// rig's image, under gVisor as user 1000, no automounted token but the
// account's own projected for an hour where kubectl reads it in-cluster,
// the deploy keys, the host key, room for the served copies, and the
// project's repositories and Forgejo's SSH address in its environment.
const gatePodSpec = `{"automountServiceAccountToken":false,"containers":[{"command":["gate"],"env":[{"name":"GATE_REPOS","value":"demo-app/demo-app"},` +
	`{"name":"FORGEJO_SSH","value":"forgejo-ssh.forgejo.svc.cluster.local:22"}],"image":"git.example/sf/gate@sha256:0000","name":"gate",` +
	`"ports":[{"containerPort":8001,"name":"kube"},{"containerPort":9418,"name":"git"}],"resources":{"limits":{"cpu":"1","memory":"512Mi"},"requests":{"cpu":"100m","memory":"128Mi"}},` +
	`"securityContext":{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}},"volumeMounts":[{"mountPath":"/srv/git","name":"git"},{"mountPath":"/keys","name":"keys","readOnly":true},` +
	`{"mountPath":"/known_hosts","name":"known-hosts","readOnly":true},{"mountPath":"/var/run/secrets/kubernetes.io/serviceaccount","name":"token","readOnly":true}]}],` +
	`"dnsConfig":{"options":[{"name":"ndots","value":"1"}]},"imagePullSecrets":[{"name":"forgejo-registry"}],"runtimeClassName":"gvisor",` +
	`"securityContext":{"runAsGroup":1000,"runAsNonRoot":true,"runAsUser":1000,"seccompProfile":{"type":"RuntimeDefault"}},"serviceAccountName":"gate",` +
	`"volumes":[{"emptyDir":{"sizeLimit":"2Gi"},"name":"git"},{"name":"keys","secret":{"secretName":"gate-keys"}},` +
	`{"name":"known-hosts","secret":{"items":[{"key":"known_hosts","path":"known_hosts"}],"secretName":"gate-keys"}},` +
	`{"name":"token","projected":{"sources":[{"serviceAccountToken":{"expirationSeconds":3600,"path":"token"}},` +
	`{"configMap":{"items":[{"key":"ca.crt","path":"ca.crt"}],"name":"kube-root-ca.crt"}}]}}]}`

// bindings are the RoleBindings the cluster holds to the ClusterRole, by
// namespace.
func (r *registerRig) bindings(t *testing.T, clusterRole string) map[string][]string {
	t.Helper()
	var list struct {
		Items []struct {
			Metadata struct{ Name, Namespace string }
			RoleRef  struct{ Kind, Name string } `json:"roleRef"`
		} `json:"items"`
	}
	if _, err := r.kc.Call(t.Context(), "GET", "/apis/rbac.authorization.k8s.io/v1/rolebindings", nil, &list); err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, rb := range list.Items {
		if rb.RoleRef.Kind == "ClusterRole" && rb.RoleRef.Name == clusterRole {
			out[rb.Metadata.Namespace] = append(out[rb.Metadata.Namespace], rb.Metadata.Name)
		}
	}
	for ns := range out {
		slices.Sort(out[ns])
	}
	return out
}

// mainCommitted gives demo-app's repository its first commit on main and
// reconciles once, so that a reconcile after it settles: without main the
// seed, the deploy branch and its protection wait at every pass.
func (r *registerRig) mainCommitted(t *testing.T) {
	t.Helper()
	r.forge.Commit(registerRepo, "main", "first", map[string]string{"README.md": "demo\n"})
	if err := r.reconcile(t); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	r.log.Reset()
}

// readKeys are repo's deploy keys titled factory-read-gate.
func (r *registerRig) readKeys(repo string) []forgetest.DeployKey {
	var keys []forgetest.DeployKey
	for _, k := range r.forge.Repo(repo).Keys {
		if k.Title == "factory-read-gate" {
			keys = append(keys, k)
		}
	}
	return keys
}

// A customer project's gate reads its own namespaces alone: the namespace
// no project lists, the account gate, one binding of it to view per
// namespace of the file, view bound nowhere else in the cluster, a network
// that lets in the project's own sandboxes and inspection pods and reaches
// the API server and Forgejo's SSH alone, and the inspection pods' own
// network, which reaches that gate alone.
func TestACustomerProjectGetsItsGateInItsOwnNamespaces(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	r.register(t)
	ns, ok := r.kube.Object("/api/v1/namespaces/" + gateNS)
	if !ok {
		t.Fatalf("no gate namespace %s", gateNS)
	}
	if got := ns["metadata"].(map[string]any)["labels"]; !reflect.DeepEqual(got,
		map[string]any{"factory/gate": "demo-app", "pod-security.kubernetes.io/enforce": "restricted"}) {
		t.Errorf("%s labels = %v", gateNS, got)
	}
	if _, ok := r.kube.Object("/api/v1/namespaces/" + gateNS + "/serviceaccounts/gate"); !ok {
		t.Errorf("no service account gate in %s", gateNS)
	}
	subject := []any{map[string]any{"kind": "ServiceAccount", "name": "gate", "namespace": gateNS}}
	for _, projectNS := range []string{"demo-staging", "demo-prod"} {
		rb, ok := r.kube.Object("/apis/rbac.authorization.k8s.io/v1/namespaces/" + projectNS + "/rolebindings/factory-gate")
		if !ok {
			t.Fatalf("no gate binding in %s", projectNS)
		}
		if got := rb["roleRef"]; !reflect.DeepEqual(got, map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "view"}) {
			t.Errorf("%s: roleRef = %v, want view", projectNS, got)
		}
		if got := rb["subjects"]; !reflect.DeepEqual(got, subject) {
			t.Errorf("%s: subjects = %v, want the gate account of %s", projectNS, got, gateNS)
		}
		if got := rb["metadata"].(map[string]any)["labels"]; !reflect.DeepEqual(got, map[string]any{"factory/project": "demo-app"}) {
			t.Errorf("%s: the binding's labels = %v, want the project's", projectNS, got)
		}
	}
	if got := r.bindings(t, "view"); !reflect.DeepEqual(got, map[string][]string{"demo-staging": {"factory-gate"}, "demo-prod": {"factory-gate"}}) {
		t.Errorf("view is bound in %v, want factory-gate alone in the project's two namespaces", got)
	}
	if got := r.bindings(t, "factoryd-gate"); !reflect.DeepEqual(got, map[string][]string{gateNS: {"factoryd"}}) {
		t.Errorf("factoryd-gate is bound in %v, want factoryd alone in the gate namespace", got)
	}
	policy := r.specJSON(t, "/apis/cilium.io/v2/namespaces/"+gateNS+"/ciliumnetworkpolicies/gate")
	const ports = `"toPorts":[{"ports":[{"port":"8001","protocol":"TCP"},{"port":"9418","protocol":"TCP"}]}]`
	for _, want := range []string{
		`"endpointSelector":{"matchLabels":{"app.kubernetes.io/name":"gate"}}`,
		`"fromEndpoints":[{"matchExpressions":[{"key":"k8s:io.cilium.k8s.namespace.labels.factory.ai/task","operator":"Exists"}],"matchLabels":{"factory/project":"demo-app"}}],` + ports,
		`"fromEndpoints":[{"matchLabels":{"factory/inspect":"demo-app","k8s:io.kubernetes.pod.namespace":"` + gateNS + `"}}],` + ports,
		`"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"kube-system","k8s:k8s-app":"kube-dns"}}],"toPorts":[{"ports":[{"port":"53","protocol":"ANY"}],"rules":{"dns":[{"matchName":"forgejo-ssh.forgejo.svc.cluster.local"}]}}]`,
		`"toEntities":["kube-apiserver"]`,
		`"toEndpoints":[{"matchLabels":{"k8s:app.kubernetes.io/name":"forgejo","k8s:io.kubernetes.pod.namespace":"forgejo"}}],"toPorts":[{"ports":[{"port":"2222","protocol":"TCP"}]}]`,
	} {
		if !strings.Contains(policy, want) {
			t.Errorf("the gate's network policy lacks %s:\n%s", want, policy)
		}
	}
	for _, refused := range []string{"world", "fromEntities", "6432", "8080", "gate-acme"} {
		if strings.Contains(policy, refused) {
			t.Errorf("the gate's network policy names %q:\n%s", refused, policy)
		}
	}
	// the inspection pods reach their own gate and kube-dns for its name alone
	inspect := r.specJSON(t, "/apis/cilium.io/v2/namespaces/"+gateNS+"/ciliumnetworkpolicies/inspect")
	want := `{"egress":[` +
		`{"toEndpoints":[{"matchLabels":{"k8s:app.kubernetes.io/name":"gate","k8s:io.kubernetes.pod.namespace":"` + gateNS + `"}}],` + ports + `},` +
		`{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"kube-system","k8s:k8s-app":"kube-dns"}}],` +
		`"toPorts":[{"ports":[{"port":"53","protocol":"ANY"}],"rules":{"dns":[{"matchName":"gate.` + gateNS + `.svc.cluster.local"}]}}]}],` +
		`"endpointSelector":{"matchLabels":{"factory/inspect":"demo-app"}}}`
	if inspect != want {
		t.Errorf("the inspection pods' network policy = %s,\nwant %s", inspect, want)
	}
}

// A namespace the project's file no longer lists loses the gate's binding
// at the next reconcile; the namespaces it still lists keep theirs.
func TestADroppedNamespaceLosesItsGateBinding(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	r.register(t)
	prod := "/apis/rbac.authorization.k8s.io/v1/namespaces/demo-prod/rolebindings/factory-gate"
	if _, ok := r.kube.Object(prod); !ok {
		t.Fatal("no gate binding in demo-prod before the namespace was dropped")
	}
	r.mainCommitted(t)
	r.record(t, strings.NewReplacer("namespaces: [demo-staging, demo-prod]", "namespaces: [demo-staging]",
		"  - {namespace: demo-prod, path: deploy/prod}\n", "").Replace(registerDemoFile("")))
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	if _, ok := r.kube.Object(prod); ok {
		t.Error("the gate's binding in demo-prod lives")
	}
	if !slices.Contains(r.lines(), "demo-prod rolebinding factory-gate: deleted") {
		t.Errorf("no line says the binding went:\n%s", r.log)
	}
	if got := r.bindings(t, "view"); !reflect.DeepEqual(got, map[string][]string{"demo-staging": {"factory-gate"}}) {
		t.Errorf("view is bound in %v, want staging alone", got)
	}
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatalf("second reconcile: %v\n%s", err, r.log)
	}
	if !slices.Contains(r.lines(), "demo-prod rolebinding factory-gate: no change") {
		t.Errorf("the dropped namespace is not looked at again:\n%s", r.log)
	}
	r.wantSettled(t)
}

// Each repository the project reads has one deploy key in Forgejo,
// read-only and titled factory-read-gate, and the gate's Secret holds
// exactly its private half per repository, under owner_name, beside
// known_hosts. A key Forgejo no longer has is made again.
func TestTheGateKeysAreReadOnlyAndOnePerRepository(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile("companions: [{repository: demo-app/lib}]\n"))
	r.forge.AddRepo("demo-app/lib", map[string]string{"README.md": "lib\n"})
	r.register(t)
	for _, repo := range []string{"demo-app/demo-app", "demo-app/lib"} {
		if keys := r.readKeys(repo); len(keys) != 1 || !keys[0].ReadOnly {
			t.Errorf("%s: read gate keys = %+v, want one read-only", repo, keys)
		}
	}
	var asked []string
	for _, q := range r.forge.Requests() {
		if q.Method == "POST" && strings.HasSuffix(q.Path, "/keys") {
			asked = append(asked, q.Path+" "+string(q.Body))
		}
	}
	if len(asked) != 3 || !strings.Contains(asked[0], `"read_only":false`) ||
		!strings.Contains(asked[1], `"read_only":true`) || !strings.Contains(asked[2], `"read_only":true`) {
		t.Errorf("Forgejo was asked for these deploy keys, want the roll's alone writable:\n%s", strings.Join(asked, "\n"))
	}
	before := r.secret(t, gateNS, "gate-keys")
	if got := slices.Sorted(maps.Keys(before)); !slices.Equal(got, []string{"demo-app_demo-app", "demo-app_lib", "known_hosts"}) {
		t.Fatalf("gate-keys holds %v, want one key per repository and known_hosts", got)
	}
	for key, private := range before {
		if key == "known_hosts" {
			if private != "forgejo-ssh.forgejo.svc.cluster.local ssh-rsa AAAAB3NzaC1yc2EAAAADAQABAAABAQ\n" {
				t.Errorf("known_hosts = %q", private)
			}
		} else if !strings.HasPrefix(private, "-----BEGIN OPENSSH PRIVATE KEY-----\n") {
			t.Errorf("%s = %q, want an OpenSSH private key", key, private)
		}
	}

	// a settled reconcile writes nothing and keeps both halves of each key
	r.mainCommitted(t)
	writes, old := len(r.forge.Calls()), r.readKeys("demo-app/demo-app")[0].ID
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	if got := r.forge.Calls()[writes:]; len(got) != 0 {
		t.Errorf("a settled reconcile wrote %v", got)
	}
	r.wantSettled(t)

	// Forgejo loses one key: the next reconcile makes it again, with a new
	// private half, and leaves the other key alone
	repo := r.forge.Repo("demo-app/demo-app")
	r.forge.Edit(func() {
		repo.Keys = slices.DeleteFunc(repo.Keys, func(k forgetest.DeployKey) bool { return k.Title == "factory-read-gate" })
	})
	r.log.Reset()
	if err := r.reconcile(t); err != nil {
		t.Fatalf("%v\n%s", err, r.log)
	}
	after := r.secret(t, gateNS, "gate-keys")
	if fresh := r.readKeys("demo-app/demo-app"); len(fresh) != 1 || !fresh[0].ReadOnly || fresh[0].ID == old || after["demo-app_demo-app"] == before["demo-app_demo-app"] {
		t.Errorf("the lost key = %+v, was %d; the private half %s", fresh, old,
			map[bool]string{true: "stands", false: "changed"}[after["demo-app_demo-app"] == before["demo-app_demo-app"]])
	}
	if after["demo-app_lib"] != before["demo-app_lib"] {
		t.Error("the other key's private half changed")
	}
	if got := r.lines(); !slices.Contains(got, "gate key demo-app/demo-app: updated") || !slices.Contains(got, "gate key demo-app/lib: no change") {
		t.Errorf("the keys' lines:\n%s", r.log)
	}
}

// publicKey is the base64 half of the public key of an OpenSSH private key:
// what Forgejo holds of a deploy key.
func publicKey(t *testing.T, private string) string {
	t.Helper()
	signer, err := ssh.ParsePrivateKey([]byte(private))
	if err != nil {
		t.Fatalf("the gate's private deploy key: %v", err)
	}
	return strings.Fields(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))[1]
}

// Two projects that read one repository keep a gate key each. The title
// factory-read-gate is every gate's, so a key of it counts as a gate's only
// when its public half is the one of the private half the gate's Secret
// holds: neither reconcile deletes the other's key, and each of the two keys
// stands over two reconciles of both projects.
func TestTwoProjectsReadingOneRepositoryEachKeepTheirOwnGateKey(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile("companions: [{repository: demo-app/lib}]\n"))
	r.forge.AddRepo("demo-app/lib", map[string]string{"README.md": "lib\n"})
	r.files["projects/acme.yaml"] = []byte(policy.Header("projects/acme.yaml") + "\n" + `repository: acme/acme
merge_rule: auto
autonomy: autonomous
objects: factory
agents: coder
process: maintenance
namespaces: [acme-staging]
environments:
  - {namespace: acme-staging, path: deploy/staging}
`)
	r.record(t, registerDemoFile("companions: [{repository: demo-app/lib}]\n"))
	for _, name := range []string{"demo-app", "acme"} {
		if _, err := r.reg.Register(t.Context(), name, false); err != nil {
			t.Fatalf("%s: %v\n%s", name, err, r.log)
		}
	}
	// the loader refuses a companion of another owner today: acme is given
	// the shared one by hand, as a later rule or a hand edit would
	acme := func() kernel.Project {
		t.Helper()
		p, ok, err := r.store.Project(t.Context(), "acme")
		if err != nil || !ok {
			t.Fatalf("acme's row: %v, %v", ok, err)
		}
		p.Companions = []policy.Companion{{Repository: "demo-app/lib"}}
		return p
	}
	for round := 0; round < 2; round++ {
		for _, p := range []kernel.Project{r.row(t), acme()} {
			if err := r.reg.Reconcile(t.Context(), p); err != nil {
				t.Fatalf("round %d, %s: %v\n%s", round, p.Name, err, r.log)
			}
		}
	}
	// two read-only keys of the title, and each project's private half is
	// the half of exactly one of them
	keys := r.readKeys("demo-app/lib")
	if len(keys) != 2 || !keys[0].ReadOnly || !keys[1].ReadOnly {
		t.Fatalf("demo-app/lib's read gate keys = %+v, want two read-only", keys)
	}
	for project, ns := range map[string]string{"demo-app": gateNS, "acme": "factory-agents-gate-acme"} {
		mine := publicKey(t, r.secret(t, ns, "gate-keys")["demo-app_lib"])
		var standing []int64
		for _, k := range keys {
			if strings.Fields(k.Key)[1] == mine {
				standing = append(standing, k.ID)
			}
		}
		if len(standing) != 1 {
			t.Errorf("%s's private half is the half of %d keys of demo-app/lib: %+v", project, len(standing), keys)
		}
	}
	// no reconcile deleted a deploy key, and the second round found both standing
	for _, c := range r.forge.Calls("DELETE") {
		if strings.Contains(c, "/keys/") {
			t.Errorf("a reconcile deleted a deploy key: %s", c)
		}
	}
	for _, project := range []string{"demo-app", "acme"} {
		if !strings.Contains(r.log.String(), "project "+project+": gate key demo-app/lib: no change") {
			t.Errorf("no reconcile found %s's key of demo-app/lib standing:\n%s", project, r.log)
		}
	}
}

// The gate's pod is what the admission policy demands of a pod factoryd
// makes: under gVisor, with no automounted token but its own, projected
// for an hour where kubectl reads it in-cluster, as user 1000 that may
// not escalate, with cpu and memory limits. The Service serves the proxy
// and the daemon, and the namespace holds the factory's pull login, which
// reads the gate image, never the project's, which cannot.
func TestTheGatePodRunsUnderTheAdmissionRules(t *testing.T) {
	r := newRegisterRig(t, registerDemoFile(""))
	r.register(t)
	if got, want := r.specJSON(t, "/apis/apps/v1/namespaces/"+gateNS+"/deployments/gate"),
		`{"replicas":1,"selector":{"matchLabels":{"app.kubernetes.io/name":"gate"}},"template":{"metadata":{"labels":{"app.kubernetes.io/name":"gate","factory/gate":"demo-app"}},"spec":`+gatePodSpec+`}}`; got != want {
		t.Errorf("the gate's Deployment spec =\n%s,\nwant\n%s", got, want)
	}
	if got, want := r.specJSON(t, "/api/v1/namespaces/"+gateNS+"/services/gate"),
		`{"ports":[{"name":"kube","port":8001,"targetPort":"kube"},{"name":"git","port":9418,"targetPort":"git"}],"selector":{"app.kubernetes.io/name":"gate"}}`; got != want {
		t.Errorf("the gate's Service = %s, want %s", got, want)
	}
	if pull := r.secret(t, gateNS, "forgejo-registry")[".dockerconfigjson"]; pull != factoryPull {
		t.Errorf("the gate namespace's pull secret = %s; want the factory's pull login %s", pull, factoryPull)
	}
}

// The Deployment mounts the host key as the directory /known_hosts holding
// the file known_hosts, so the file gate.sh reads by default is the two together.
func TestTheGateDeploymentMountsTheFileGateShReads(t *testing.T) {
	script, err := os.ReadFile(filepath.Join("..", "..", "gate", "gate.sh"))
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`known_hosts=\$\{GATE_KNOWN_HOSTS:-([^}]*)\}`).FindSubmatch(script)
	if m == nil {
		t.Fatal("gate/gate.sh sets no default for known_hosts")
	}
	var spec struct {
		Containers []struct {
			VolumeMounts []struct{ Name, MountPath string }
		}
		Volumes []struct {
			Name   string
			Secret struct{ Items []struct{ Key, Path string } }
		}
	}
	if err := json.Unmarshal([]byte(gatePodSpec), &spec); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, v := range spec.Volumes {
		for _, mount := range spec.Containers[0].VolumeMounts {
			if v.Name == "known-hosts" && mount.Name == "known-hosts" {
				got = append(got, mount.MountPath+"/"+v.Secret.Items[0].Path)
			}
		}
	}
	if !slices.Equal(got, []string{string(m[1])}) {
		t.Errorf("the Deployment mounts the host key file at %q, gate.sh reads %q", got, m[1])
	}
}
