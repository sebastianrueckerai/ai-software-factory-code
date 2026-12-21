package projects

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/crypto/ssh"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kube"
)

// The gate's fixed names.
const (
	// gateName is the name of the gate's ServiceAccount, Deployment,
	// Service and network policy.
	gateName = "gate"
	// gateBinding binds the gate's account to view in a project namespace.
	gateBinding = "factory-gate"
	// gateKeys is the Secret of the gate's namespace: the deploy keys and
	// the host key.
	gateKeys = "gate-keys"
	// gateKeyTitle is the title of the read-only deploy key each repository
	// the project reads gets for its gate.
	gateKeyTitle = "factory-read-gate"
	// gateRole is the ClusterRole factoryd is bound to in a gate namespace
	// (k8s/factoryd.yaml).
	gateRole = "factoryd-gate"
	// inspectName is the name of the inspection pods' network policy.
	inspectName = "inspect"
	// knownHosts is the gate-keys key of the known_hosts line gate.sh reads.
	knownHosts = "known_hosts"
	// serviceAccountPath is where a pod's service-account token lives, where kubectl
	// reads it in-cluster.
	serviceAccountPath = "/var/run/secrets/kubernetes.io/serviceaccount"
)

// gate makes and keeps the gate of customer project p (the read gate,
// gate/gate.sh): the namespace kernel.GateNamespace(p.Name), which no
// project lists, the account gate bound to view in each of the project's
// namespaces and nowhere else, one read-only deploy key per repository the
// project reads, the pod that serves kubectl proxy and git daemon with
// them, its Service, its network policy and the inspection pods' own, which
// reaches the gate alone. A project not registered yet waits: its keys
// need its repository. A failing step logs its line; an object that fails
// alone does not stop the rest.
func (run *reconcileRun) gate(ctx context.Context, p kernel.Project) {
	if !p.Minted() {
		run.line("gate", Waiting)
		return
	}
	ns := kernel.GateNamespace(p.Name)
	labels := map[string]string{kube.GateLabel: p.Name}
	core := "/api/v1/namespaces/" + ns
	rbac := "/apis/rbac.authorization.k8s.io/v1/namespaces/"
	c, err := run.r.Kube.Apply(ctx, core, map[string]any{
		"apiVersion": "v1", "kind": "Namespace",
		"metadata": map[string]any{"name": ns, "labels": map[string]string{
			kube.GateLabel: p.Name, "pod-security.kubernetes.io/enforce": "restricted"}},
	})
	if run.fail("namespace "+ns, err) {
		return
	}
	run.line("namespace "+ns, c)
	// factoryd's own rights in the namespace come first: the rest uses them
	run.apply(ctx, ns+" rolebinding factoryd", rbac+ns+"/rolebindings/factoryd", roleBinding(ns, "factoryd", gateRole, labels,
		map[string]any{"kind": "ServiceAccount", "name": "factoryd", "namespace": run.r.FactoryNamespace}))
	run.apply(ctx, ns+" serviceaccount "+gateName, core+"/serviceaccounts/"+gateName, map[string]any{
		"apiVersion": "v1", "kind": "ServiceAccount",
		"metadata": map[string]any{"name": gateName, "namespace": ns, "labels": labels},
	})
	for _, projectNS := range p.Namespaces {
		run.apply(ctx, projectNS+" rolebinding "+gateBinding, rbac+projectNS+"/rolebindings/"+gateBinding,
			roleBinding(projectNS, gateBinding, "view", map[string]string{kube.ProjectLabel: p.Name},
				map[string]any{"kind": "ServiceAccount", "name": gateName, "namespace": ns}))
	}
	run.gateBindings(ctx, p, rbac)
	run.gateKeys(ctx, p, ns, labels)
	// the gate's pod and the inspection pods pull the factory's image, which
	// a project's pull login cannot read: the copy is the factory's own
	object := ns + " secret " + run.r.PullSecret
	data, err := run.r.Kube.GetSecretData(ctx, run.r.FactoryNamespace, run.r.PullSecret)
	if !run.fail(object, err) {
		run.apply(ctx, object, core+"/secrets/"+run.r.PullSecret, map[string]any{
			"apiVersion": "v1", "kind": "Secret", "type": "kubernetes.io/dockerconfigjson",
			"metadata": map[string]any{"name": run.r.PullSecret, "namespace": ns, "labels": labels},
			"data":     map[string]string{".dockerconfigjson": base64.StdEncoding.EncodeToString([]byte(data[".dockerconfigjson"]))},
		})
	}
	run.apply(ctx, ns+" deployment "+gateName, "/apis/apps/v1/namespaces/"+ns+"/deployments/"+gateName,
		gateDeployment(p, run.r.GateImage, run.r.PullSecret, run.r.ForgejoSSH))
	run.apply(ctx, ns+" service "+gateName, core+"/services/"+gateName, gateService(p))
	policy, err := gateNetworkPolicy(p, run.r.ForgejoSSH)
	if !run.fail(ns+" networkpolicy "+gateName, err) {
		run.apply(ctx, ns+" networkpolicy "+gateName, "/apis/cilium.io/v2/namespaces/"+ns+"/ciliumnetworkpolicies/"+gateName, map[string]any{
			"apiVersion": "cilium.io/v2", "kind": "CiliumNetworkPolicy",
			"metadata": map[string]any{"name": gateName, "namespace": ns, "labels": labels},
			"spec":     policy,
		})
	}
	run.apply(ctx, ns+" networkpolicy "+inspectName, "/apis/cilium.io/v2/namespaces/"+ns+"/ciliumnetworkpolicies/"+inspectName, map[string]any{
		"apiVersion": "cilium.io/v2", "kind": "CiliumNetworkPolicy",
		"metadata": map[string]any{"name": inspectName, "namespace": ns, "labels": labels},
		"spec":     inspectNetworkPolicy(p),
	})
}

// inspectNetworkPolicy is the network of the project's inspection pods
// (factoryd.Inspect): out to the gate of their own namespace alone, on the
// proxy and the daemon, and to kube-dns for the gate's name alone. No
// inspection pod reaches the API server, Forgejo or any address outside
// the cluster.
func inspectNetworkPolicy(p kernel.Project) map[string]any {
	return map[string]any{
		"endpointSelector": map[string]any{"matchLabels": map[string]string{kube.InspectLabel: p.Name}},
		"egress": []any{
			map[string]any{"toEndpoints": []any{map[string]any{"matchLabels": map[string]string{
				"k8s:io.kubernetes.pod.namespace": kernel.GateNamespace(p.Name), "k8s:app.kubernetes.io/name": gateName}}},
				"toPorts": ciliumPorts("TCP", strconv.Itoa(kernel.GateKubePort), strconv.Itoa(kernel.GateGitPort))},
			map[string]any{"toEndpoints": []any{map[string]any{"matchLabels": map[string]string{
				"k8s:io.kubernetes.pod.namespace": "kube-system", "k8s:k8s-app": "kube-dns"}}},
				"toPorts": []any{map[string]any{"ports": []any{map[string]any{"port": "53", "protocol": "ANY"}},
					"rules": map[string]any{"dns": []any{map[string]any{"matchName": kernel.GateService(p.Name)}}}}}},
		},
	}
}

// ciliumPorts is a toPorts clause of the ports on proto.
func ciliumPorts(proto string, ps ...string) []any {
	var out []any
	for _, port := range ps {
		out = append(out, map[string]any{"port": port, "protocol": proto})
	}
	return []any{map[string]any{"ports": out}}
}

// gateBindings deletes the gate's binding to view in every namespace
// labelled with the project that the project's file no longer lists.
func (run *reconcileRun) gateBindings(ctx context.Context, p kernel.Project, rbac string) {
	nss, err := run.r.Kube.NamespacesByLabel(ctx, kube.ProjectLabel, p.Name)
	if run.fail("gate bindings", err) {
		return
	}
	for _, ns := range slices.Sorted(slices.Values(nss)) {
		if !slices.Contains(p.Namespaces, ns) {
			_ = run.dropGateBinding(ctx, rbac, ns) // its line logs a failure, the next reconcile tries again
		}
	}
}

// dropGateBinding deletes the gate's binding to view in namespace ns and
// logs what it did: the stale pass drops one in a namespace the project no
// longer lists, the gate's check every one of a gate that reads beyond
// its cut. The answer is the error of the delete.
func (run *reconcileRun) dropGateBinding(ctx context.Context, rbac, ns string) error {
	object := ns + " rolebinding " + gateBinding
	found, err := run.r.Kube.Delete(ctx, rbac+ns+"/rolebindings/"+gateBinding)
	switch {
	case run.fail(object, err):
	case found:
		run.line(object, kube.Deleted)
	default:
		run.line(object, kube.Unchanged)
	}
	return err
}

// gateKeys keeps the Secret gate-keys of the gate's namespace: the private
// half of one read-only deploy key per repository the project reads, under
// owner_name as gate.sh looks it up, and known_hosts, Forgejo's host key
// under the name the gate reaches it. A key is made anew when Forgejo
// lacks it or the Secret its half, and the Secret is written before the
// new key reaches Forgejo: a run cut between the two leaves Forgejo
// without a key, which the next reconcile makes again, never with a key
// whose private half is lost.
func (run *reconcileRun) gateKeys(ctx context.Context, p kernel.Project, ns string, labels map[string]string) {
	object := ns + " secret " + gateKeys
	data, err := run.r.Kube.GetSecretData(ctx, ns, gateKeys)
	if err != nil && !errors.Is(err, kernel.ErrNotFound) {
		run.fail(object, err)
		return
	}
	want := map[string]string{}
	if old := data[knownHosts]; old != "" {
		want[knownHosts] = old
	}
	if run.r.HostKey != nil {
		key, err := run.r.HostKey(ctx)
		if err == nil {
			want[knownHosts], err = knownHostsLine(run.r.ForgejoSSH, key)
		}
		run.fail(object+" "+knownHosts, err)
	}
	var made []gateKey
	for _, repository := range p.ReadRepositories() {
		key := strings.Replace(repository, "/", "_", 1)
		if private := data[key]; private != "" {
			want[key] = private
		}
		fresh, err := run.gateKey(ctx, repository, data[key])
		if run.fail("gate key "+repository, err) {
			continue
		}
		if fresh == nil {
			run.line("gate key "+repository, kube.Unchanged)
			continue
		}
		want[key] = fresh.private
		made = append(made, *fresh)
	}
	encoded := make(map[string]string, len(want))
	for k, v := range want {
		encoded[k] = base64.StdEncoding.EncodeToString([]byte(v))
	}
	if !run.apply(ctx, object, "/api/v1/namespaces/"+ns+"/secrets/"+gateKeys, map[string]any{
		"apiVersion": "v1", "kind": "Secret",
		"metadata": map[string]any{"name": gateKeys, "namespace": ns, "labels": labels},
		"data":     encoded,
	}) {
		return
	}
	for _, k := range made {
		if _, err := run.r.Forgejo.AddDeployKey(ctx, k.repo, gateKeyTitle, k.public, true); !run.fail("gate key "+k.repo.String(), err) {
			run.line("gate key "+k.repo.String(), k.change)
		}
	}
}

// gateKey is a deploy key made for repo, its public half waiting for the
// Secret to hold the private one.
type gateKey struct {
	repo            kernel.Repo
	public, private string
	change          kube.Change
}

// gateKey is the key repository needs made, nil when the one it has
// stands. Every project's gate titles its key factory-read-gate, and two
// projects may read one repository, so a key of that title is this gate's
// only when its public half is the one of private, the half the Secret
// keeps. The other gates' keys are never deleted. A key of the title that
// may write is junk: it goes.
func (run *reconcileRun) gateKey(ctx context.Context, repository, private string) (*gateKey, error) {
	repo, err := kernel.SplitRepo(repository)
	if err != nil {
		return nil, err
	}
	keys, err := run.r.Forgejo.DeployKeys(ctx, repo)
	if err != nil {
		return nil, err
	}
	mine, standing, changed := publicKey(private), false, private != ""
	for _, k := range keys {
		if k.Title != gateKeyTitle {
			continue
		}
		switch {
		case !k.ReadOnly:
			if err := run.r.Forgejo.DeleteDeployKey(ctx, repo, k.ID); err != nil {
				return nil, err
			}
			changed = true
		case mine != "" && keyBlob(k.Key) == mine:
			standing = true
		}
	}
	if standing {
		return nil, nil
	}
	public, priv, err := NewDeployKey(run.p.Name + " read gate")
	if err != nil {
		return nil, err
	}
	change := kube.Created
	if changed {
		change = kube.Updated
	}
	return &gateKey{repo: repo, public: public, private: priv, change: change}, nil
}

// publicKey is the base64 half of the public key of an OpenSSH private key,
// "" for none or one that cannot be read: a half that stands for nothing
// is replaced by the next key.
func publicKey(private string) string {
	signer, err := ssh.ParsePrivateKey([]byte(private))
	if err != nil {
		return ""
	}
	return keyBlob(string(ssh.MarshalAuthorizedKey(signer.PublicKey())))
}

// keyBlob is the base64 half of an authorized key line, its type and its
// comment left out; a bare line is the half alone.
func keyBlob(line string) string {
	f := strings.Fields(line)
	if len(f) < 2 {
		return strings.TrimSpace(line)
	}
	return f[1]
}

// knownHostsLine is the known_hosts line of addr, host:port, and Forgejo's
// host key: OpenSSH names the address by its host on port 22, else by
// [host]:port.
func knownHostsLine(addr, key string) (string, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", fmt.Errorf("Forgejo's SSH address %q: %w", addr, err)
	}
	if port != "22" {
		host = "[" + host + "]:" + port
	}
	return host + " " + key + "\n", nil
}

// gateDeployment is the gate's Deployment: one pod of the gate image
// running the program gate (gate/gate.sh) under gVisor as its user 1000,
// with no automounted token but the account's own, projected for an hour,
// and the cluster's CA, where kubectl reads them in-cluster, with the
// deploy keys, the host key and room for the served copies.
func gateDeployment(p kernel.Project, image, pullSecret, ssh string) map[string]any {
	ns := kernel.GateNamespace(p.Name)
	ours := map[string]string{"app.kubernetes.io/name": gateName, kube.GateLabel: p.Name}
	return map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"name": gateName, "namespace": ns, "labels": map[string]string{kube.GateLabel: p.Name}},
		"spec": map[string]any{
			"replicas": 1,
			"selector": map[string]any{"matchLabels": map[string]string{"app.kubernetes.io/name": gateName}},
			"template": map[string]any{
				"metadata": map[string]any{"labels": ours},
				"spec": map[string]any{
					"serviceAccountName":           gateName,
					"runtimeClassName":             "gvisor",
					"automountServiceAccountToken": false,
					"securityContext": map[string]any{"runAsNonRoot": true, "runAsUser": 1000, "runAsGroup": 1000,
						"seccompProfile": map[string]any{"type": "RuntimeDefault"}},
					"imagePullSecrets": []any{map[string]any{"name": pullSecret}},
					// FQDN service names resolve on the first query; search-path
					// expansions would be refused by the DNS allowlist
					"dnsConfig": map[string]any{"options": []any{map[string]any{"name": "ndots", "value": "1"}}},
					"containers": []any{map[string]any{
						"name": gateName, "image": image, "command": []any{gateName},
						"ports": []any{map[string]any{"name": "kube", "containerPort": kernel.GateKubePort},
							map[string]any{"name": "git", "containerPort": kernel.GateGitPort}},
						"env": []any{
							map[string]any{"name": "GATE_REPOS", "value": strings.Join(p.ReadRepositories(), " ")},
							map[string]any{"name": "FORGEJO_SSH", "value": ssh},
						},
						"securityContext": map[string]any{"allowPrivilegeEscalation": false, "capabilities": map[string]any{"drop": []any{"ALL"}}},
						"resources": map[string]any{
							"requests": map[string]any{"cpu": "100m", "memory": "128Mi"},
							"limits":   map[string]any{"cpu": "1", "memory": "512Mi"},
						},
						"volumeMounts": []any{
							map[string]any{"name": "git", "mountPath": "/srv/git"},
							map[string]any{"name": "keys", "mountPath": "/keys", "readOnly": true},
							map[string]any{"name": "known-hosts", "mountPath": "/known_hosts", "readOnly": true},
							map[string]any{"name": "token", "mountPath": serviceAccountPath, "readOnly": true},
						},
					}},
					"volumes": []any{
						map[string]any{"name": "git", "emptyDir": map[string]any{"sizeLimit": "2Gi"}},
						map[string]any{"name": "keys", "secret": map[string]any{"secretName": gateKeys}},
						map[string]any{"name": "known-hosts", "secret": map[string]any{"secretName": gateKeys,
							"items": []any{map[string]any{"key": knownHosts, "path": knownHosts}}}},
						map[string]any{"name": "token", "projected": map[string]any{"sources": []any{
							map[string]any{"serviceAccountToken": map[string]any{"path": "token", "expirationSeconds": 3600}},
							map[string]any{"configMap": map[string]any{"name": "kube-root-ca.crt",
								"items": []any{map[string]any{"key": "ca.crt", "path": "ca.crt"}}}},
						}}},
					},
				},
			},
		},
	}
}

// gateService is the gate's Service: kubectl proxy on kernel.GateKubePort
// and git daemon on kernel.GateGitPort.
func gateService(p kernel.Project) map[string]any {
	ns := kernel.GateNamespace(p.Name)
	return map[string]any{
		"apiVersion": "v1", "kind": "Service",
		"metadata": map[string]any{"name": gateName, "namespace": ns, "labels": map[string]string{kube.GateLabel: p.Name}},
		"spec": map[string]any{
			"selector": map[string]any{"app.kubernetes.io/name": gateName},
			"ports": []any{
				map[string]any{"name": "kube", "port": kernel.GateKubePort, "targetPort": "kube"},
				map[string]any{"name": "git", "port": kernel.GateGitPort, "targetPort": "git"},
			},
		},
	}
}

// gateNetworkPolicy is the gate's network: in, the project's sandboxes
// (pods of its factory/project label in task namespaces) and its
// inspection pods in the gate's own namespace, on the proxy and the
// daemon; out, the API server, and kube-dns for the name of Forgejo's SSH
// alone and its port. No gate reaches another.
func gateNetworkPolicy(p kernel.Project, ssh string) (map[string]any, error) {
	host, _, err := net.SplitHostPort(ssh)
	if err != nil {
		return nil, fmt.Errorf("Forgejo's SSH address %q: %w", ssh, err)
	}
	served := ciliumPorts("TCP", strconv.Itoa(kernel.GateKubePort), strconv.Itoa(kernel.GateGitPort))
	return map[string]any{
		"endpointSelector": map[string]any{"matchLabels": map[string]string{"app.kubernetes.io/name": gateName}},
		"ingress": []any{
			map[string]any{"fromEndpoints": []any{map[string]any{
				"matchLabels":      map[string]string{kube.ProjectLabel: p.Name},
				"matchExpressions": []any{map[string]any{"key": "k8s:io.cilium.k8s.namespace.labels.factory.ai/task", "operator": "Exists"}},
			}}, "toPorts": served},
			map[string]any{"fromEndpoints": []any{map[string]any{"matchLabels": map[string]string{
				"k8s:io.kubernetes.pod.namespace": kernel.GateNamespace(p.Name), kube.InspectLabel: p.Name}}},
				"toPorts": served},
		},
		"egress": []any{
			map[string]any{"toEndpoints": []any{map[string]any{"matchLabels": map[string]string{
				"k8s:io.kubernetes.pod.namespace": "kube-system", "k8s:k8s-app": "kube-dns"}}},
				"toPorts": []any{map[string]any{"ports": []any{map[string]any{"port": "53", "protocol": "ANY"}},
					"rules": map[string]any{"dns": []any{map[string]any{"matchName": host}}}}}},
			map[string]any{"toEntities": []any{"kube-apiserver"}},
			map[string]any{"toEndpoints": []any{map[string]any{"matchLabels": map[string]string{
				"k8s:io.kubernetes.pod.namespace": "forgejo", "k8s:app.kubernetes.io/name": "forgejo"}}},
				"toPorts": ciliumPorts("TCP", "2222")},
		},
	}, nil
}
