package chain_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// envOf is a container's env values by name.
func envOf(c map[string]any) map[string]string {
	out := map[string]string{}
	for _, e := range c["env"].([]any) {
		m := e.(map[string]any)
		if v, ok := m["value"].(string); ok {
			out[m["name"].(string)] = v
		}
	}
	return out
}

// mountsOf are a container's mounts as "name path", " ro" for a read-only one.
func mountsOf(c map[string]any) []string {
	var out []string
	for _, m := range c["volumeMounts"].([]any) {
		mm := m.(map[string]any)
		s := fmt.Sprint(mm["name"], " ", mm["mountPath"])
		if mm["readOnly"] == true {
			s += " ro"
		}
		out = append(out, s)
	}
	return out
}

func initsOf(pod map[string]any) []any {
	inits, _ := spec(pod)["initContainers"].([]any)
	return inits
}

// egressOf is the spec of namespace id's egress policy.
func (r *ciRig) egressOf(id int64) any {
	return r.object("/apis/cilium.io/v2/namespaces/" + ns(id) + "/ciliumnetworkpolicies/ci-egress")["spec"]
}

// vmIP is the public IPv4 of the one server of the project.
func (r *ciRig) vmIP() string {
	r.t.Helper()
	servers, err := r.hc.Servers(context.Background(), "")
	if err != nil || len(servers) != 1 {
		r.t.Fatalf("servers %+v, %v; want one", servers, err)
	}
	return servers[0].IPv4()
}

// creates counts the servers asked for so far.
func (r *ciRig) creates() int {
	n := 0
	for _, c := range r.cloud.Calls() {
		if c == "POST /servers" {
			n++
		}
	}
	return n
}

// A pr-untrusted-build job gets a throwaway VM: its firewall, then its
// server. The runner pod carries the VM's address and a mounted client
// pair that chains to the CA the VM trusts, waits for buildkitd in an init
// container under the runner's own limits, and reaches exactly that VM on
// the buildkitd port, the build cache, the store's token service through
// the edge gateway and Docker Hub's token service.
func TestABuildJobGetsAVMOnlyItsRunnerReaches(t *testing.T) {
	r := newCIRig(t)
	r.job(50, "image", "pr-untrusted-build")
	r.run(func() {
		calls := r.cloud.Calls()
		fw, srv := slices.Index(calls, "POST /firewalls"), slices.Index(calls, "POST /servers")
		if fw < 0 || srv < fw {
			t.Fatalf("hetzner calls %v, want the firewall, then the server", calls)
		}
		rows, _ := r.reg.OpenByOwner(context.Background(), "ci", "50")
		if len(rows) != 2 {
			t.Fatalf("registry rows of job 50: %+v", rows)
		}
		ip := r.vmIP()
		pod := r.pod(50)
		c := container(pod)
		env := envOf(c)
		if env["BUILDKIT_HOST"] != "tcp://"+ip+":1234" || env["BUILDKIT_TLS_DIR"] != "/var/run/secrets/buildkit" || env["BUILDKIT_TLS_SERVERNAME"] != "buildkitd" {
			t.Fatalf("runner env %v", env)
		}
		if !slices.Contains(mountsOf(c), "buildkit-client /var/run/secrets/buildkit ro") {
			t.Fatalf("mounts %v", mountsOf(c))
		}
		sameJSON(t, "volumes", spec(pod)["volumes"], `[{"name":"workspace","emptyDir":{"sizeLimit":"8Gi"}},{"name":"home","emptyDir":{"sizeLimit":"2Gi"}},
			{"name":"tmp","emptyDir":{"sizeLimit":"4Gi"}},{"name":"registration","secret":{"secretName":"ci-runner-registration"}},
			{"name":"cache","emptyDir":{"sizeLimit":"8Gi"}},{"name":"modcache","emptyDir":{"sizeLimit":"8Gi"}},
			{"name":"buildkit-client","secret":{"secretName":"buildkit-client"}}]`)

		pair := r.secretData(ns(50), "buildkit-client")
		if len(pair) != 3 {
			t.Fatalf("buildkit-client keys %v", pair)
		}
		pool := x509.NewCertPool()
		pool.AppendCertsFromPEM([]byte(pair["ca.pem"]))
		cert, err := tls.X509KeyPair([]byte(pair["cert.pem"]), []byte(pair["key.pem"]))
		if err != nil {
			t.Fatal(err)
		}
		leaf, _ := x509.ParseCertificate(cert.Certificate[0])
		if _, err := leaf.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: time.Now(), KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
			t.Fatalf("the client pair does not chain to the CA: %v", err)
		}
		var created struct {
			UserData string `json:"user_data"`
		}
		for _, req := range r.cloud.Requests() {
			if req.Method == "POST" && strings.HasSuffix(req.Path, "/servers") {
				_ = json.Unmarshal(req.Body, &created)
			}
		}
		if !strings.Contains(created.UserData, strings.TrimSpace(pair["ca.pem"])) {
			t.Fatal("the VM does not trust the CA the runner's pair chains to")
		}

		inits := initsOf(pod)
		if len(inits) != 1 {
			t.Fatalf("init containers %v", inits)
		}
		init := inits[0].(map[string]any)
		cmd := fmt.Sprint(init["command"])
		if init["name"] != "buildkitd-ready" || init["image"] != ciImage || !strings.HasPrefix(cmd, "[/bin/sh -c if timeout 180 sh -c 'until buildctl") ||
			!strings.HasSuffix(cmd, `then echo ready > /dev/termination-log; exit 0; fi; test -n "${BUILDKITD_LAST_TRY:-}"]`) {
			t.Fatalf("init container %v", init)
		}
		sameJSON(t, "init security", init["securityContext"], mustString(t, c["securityContext"]))
		sameJSON(t, "init resources", init["resources"], mustString(t, c["resources"]))
		if ie := envOf(init); ie["BUILDKIT_HOST"] != env["BUILDKIT_HOST"] || ie["BUILDKITD_LAST_TRY"] != "" {
			t.Fatalf("init env %v", ie)
		}
		if !slices.Contains(mountsOf(init), "buildkit-client /var/run/secrets/buildkit ro") {
			t.Fatalf("init mounts %v", mountsOf(init))
		}

		sameJSON(t, "build egress", r.egressOf(50), `{"endpointSelector":{"matchLabels":{"app.kubernetes.io/name":"ci-runner"}},
			"egressDeny":[{"toCIDR":["169.254.169.254/32"]}],
			"egress":[
			{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"forgejo","k8s:app.kubernetes.io/name":"forgejo"}}],"toPorts":[{"ports":[{"port":"3000","protocol":"TCP"}]}]},
			{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"platform","k8s:app.kubernetes.io/name":"athens"}}],"toPorts":[{"ports":[{"port":"3000","protocol":"TCP"}]}]},
			{"toFQDNs":[{"matchName":"data.forgejo.org"},{"matchName":"registry.npmjs.org"},{"matchName":"auth.docker.io"}],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]},
			{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"kube-system","k8s:k8s-app":"kube-dns"}}],
			 "toPorts":[{"ports":[{"port":"53","protocol":"ANY"}],"rules":{"dns":[{"matchName":"data.forgejo.org"},{"matchName":"registry.npmjs.org"},{"matchName":"auth.docker.io"},
			 {"matchName":"forgejo-http.forgejo.svc.cluster.local"},{"matchName":"athens.platform.svc.cluster.local"},
			 {"matchName":"build-cache.forgejo.svc.cluster.local"},{"matchName":"git.aisoftwarefactory.world"}]}}]},
			{"toCIDR":["`+ip+`/32"],"toPorts":[{"ports":[{"port":"1234","protocol":"TCP"}]}]},
			{"toEntities":["ingress"],"toPorts":[{"ports":[{"port":"443","protocol":"TCP"}]}]},
			{"toEndpoints":[{"matchLabels":{"k8s:io.kubernetes.pod.namespace":"forgejo","k8s:app.kubernetes.io/name":"build-cache"}}],"toPorts":[{"ports":[{"port":"5000","protocol":"TCP"}]}]}]}`)
	})
}

func mustString(t *testing.T, v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// At most the VM cap of build VMs live at once: a further build job stays
// queued in Forgejo while ordinary jobs still spawn, and it gets the VM
// once a finished job's is released.
func TestBuildJobsWaitForAVMSlot(t *testing.T) {
	r := newCIRig(t)
	r.vmMax = 1
	j1 := r.job(1, "image", "pr-untrusted-build")
	r.job(2, "image", "pr-untrusted-build")
	r.job(3, "check", "pr-untrusted")
	r.run(func() {
		r.poll()
		if got := r.namespaces(); !slices.Equal(got, []string{ns(1), ns(3)}) || r.creates() != 1 {
			t.Fatalf("namespaces %v, %d servers: want job 2 queued behind the one slot", got, r.creates())
		}
		if !strings.Contains(r.logs.String(), "ci spawner: job 2 (pr-untrusted-build) stays queued: no build VM slot (1 live at most, or backing off a provider failure)") {
			t.Fatalf("log:\n%s", r.logs)
		}
		r.setPod(1, `{"phase":"Succeeded"}`)
		r.setJob(j1, "success", 0)
		r.poll()
		if r.namespace(2) == nil || r.creates() != 2 || len(r.cloud.Servers()) != 1 {
			t.Fatalf("namespaces %v, servers %v: want job 2 served on the released slot", r.namespaces(), r.cloud.Servers())
		}
	})
}

// Teardown releases the job's server and firewall and closes their rows,
// whatever ended the job.
func TestTheTeardownReleasesTheVM(t *testing.T) {
	for _, phase := range []string{"Succeeded", "Failed"} {
		t.Run(phase, func(t *testing.T) {
			r := newCIRig(t)
			j := r.job(52, "image", "pr-untrusted-build")
			r.run(func() {
				r.setPod(52, `{"phase":"`+phase+`"}`)
				r.setJob(j, "failure", 0)
				r.poll()
				if r.namespace(52) != nil || len(r.cloud.Servers()) != 0 || len(r.cloud.Firewalls()) != 0 || len(r.deleted()) != 1 {
					t.Fatalf("namespace %v, servers %v, firewalls %v, deleted %v", r.namespace(52) != nil, r.cloud.Servers(), r.cloud.Firewalls(), r.deleted())
				}
				if open, _ := r.reg.Open(context.Background(), "ci"); len(open) != 0 {
					t.Fatalf("open rows %+v", open)
				}
			})
		})
	}
}

// A VM that cannot be created fails the setup: the registration goes back,
// the firewall goes, the next poll removes the half-built namespace, and
// for a minute no build job is claimed, so an outage costs no registration
// per poll. Then the job is claimed again.
func TestAVMThatCannotBeCreatedRollsBackAndBacksOff(t *testing.T) {
	r := newCIRig(t)
	r.cfg.PollInterval = 20 * time.Second
	r.cloud.Fail("POST /servers", 403, "resource_limit_exceeded", "Primary IP limit exceeded")
	r.job(53, "image", "pr-untrusted-build")
	r.run(func() {
		if r.pod(53) != nil || len(r.deleted()) != 1 || len(r.cloud.Firewalls()) != 0 {
			t.Fatalf("pod %v, deleted %v, firewalls %v", r.pod(53) != nil, r.deleted(), r.cloud.Firewalls())
		}
		if open, _ := r.reg.Open(context.Background(), "ci"); len(open) != 0 {
			t.Fatalf("open rows %+v", open)
		}
		r.wait(40 * time.Second)
		if r.namespace(53) != nil || len(r.registered()) != 1 {
			t.Fatalf("namespace %v, registered %v: want the half-built namespace gone and no claim while backing off", r.namespace(53) != nil, r.registered())
		}
		r.poll()
		if r.pod(53) == nil || len(r.registered()) != 2 {
			t.Fatalf("pod %v, registered %v: want the job claimed after the minute", r.pod(53) != nil, r.registered())
		}
	})
}
