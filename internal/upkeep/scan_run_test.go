package upkeep_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

var scanRepo = kernel.Repo{Owner: "shop", Name: "shop"}

const (
	scanRepoURL  = "http://" + scanForgeHost + ":3000/shop/shop.git"
	scanStoreURL = "http://" + scanForgeHost + ":3000/api/packages/upstream/generic/osv-database/20261208"
)

func scanRunOf() factoryd.ScanRun {
	return factoryd.ScanRun{Repo: scanRepo, URL: scanRepoURL, Commit: "m1", Store: scanStoreURL,
		DB: factoryd.Database{Version: "20261208", Ecosystems: []string{"Go", "npm"}}}
}

// scanResultLog is what a scan pod prints for an inventory and a scan.
func scanResultLog(t *testing.T, inventory, scan string) string {
	t.Helper()
	return scanTarLog(t, "go: downloading\n", "scan: result", "scan: end", map[string]string{"./inventory.json": inventory, "./scan.json": scan}, nil)
}

func newScanRigWithRepo(t *testing.T) *scanRig {
	t.Helper()
	r := newScanRig(t)
	r.Forge.AddRepo("shop/shop", map[string]string{"README.md": "x"})
	return r
}

// The pod runs the CI runner image over main at the commit with a read token
// of the bot on the repository alone, the store's copy as its database, the
// held ecosystems in its Secret, and reaches the in-cluster forge alone. Its
// token is revoked and its namespace gone when it ends.
func TestScanRunsOnePodWithAReadTokenOfTheBotOnTheRepositoryAlone(t *testing.T) {
	r := newScanRigWithRepo(t)
	r.Run(func(p scanPod) (string, int32) {
		toks := r.Forge.Tokens(r.Forge.BotUser)
		if len(toks) != 1 || !slices.Equal(toks[0].Scopes, []string{"read:repository"}) || !slices.Equal(toks[0].Repositories, []string{"shop/shop"}) ||
			!strings.HasPrefix(toks[0].Name, "vulnerability-scan-") || toks[0].Secret != p.secret["password"] {
			t.Errorf("tokens while the pod runs: %+v, pod password %q", toks, p.secret["password"])
		}
		return scanResultLog(t, `{"results":[]}`, `{"results":[]}`), 0
	})
	got, err := r.Pod.Scan(t.Context(), scanRunOf())
	if err != nil || !reflect.DeepEqual(got, factoryd.ScanResult{}) {
		t.Fatalf("Scan = %+v, %v", got, err)
	}
	pods := r.Pods()
	if len(pods) != 1 {
		t.Fatalf("pods %d, want 1", len(pods))
	}
	p := pods[0]
	if p.name != "vulnerability-scan" || !strings.HasPrefix(p.ns, "factory-agents-upstream-") {
		t.Errorf("pod %s in %s", p.name, p.ns)
	}
	if want := (map[string]string{"held": "Go\nnpm\n", "user": "factory-agent", "password": p.secret["password"]}); !reflect.DeepEqual(p.secret, want) || p.secret["password"] == "" {
		t.Errorf("the pod's Secret = %v", p.secret)
	}
	c := p.container()
	if c["image"] != scanRunnerImage || c["name"] != "scan" {
		t.Errorf("container %v %v", c["name"], c["image"])
	}
	if cmd := c["command"].([]any); len(cmd) != 3 || cmd[0] != "bash" || cmd[1] != "-c" || !strings.Contains(cmd[2].(string), "osv-scanner") {
		t.Errorf("command %v", cmd)
	}
	env, _ := json.Marshal(c["env"])
	if want := `[{"name":"REPO_URL","value":"` + scanRepoURL + `"},{"name":"REPO_COMMIT","value":"m1"},{"name":"DATABASE_URL","value":"` + scanStoreURL + `"}]`; string(env) != want {
		t.Errorf("env %s, want %s", env, want)
	}
	spec := p.spec["spec"].(map[string]any)
	if spec["runtimeClassName"] != "gvisor" || spec["automountServiceAccountToken"] != false {
		t.Errorf("pod spec: runtimeClassName %v, automount %v", spec["runtimeClassName"], spec["automountServiceAccountToken"])
	}
	if left := r.Forge.Tokens(r.Forge.BotUser); len(left) != 0 {
		t.Errorf("tokens left after the run: %+v", left)
	}
	if _, ok := r.Kube.Object("/api/v1/namespaces/" + p.ns); ok {
		t.Errorf("namespace %s still exists", p.ns)
	}
}

// The pod's policy admits the forge's HTTP port and DNS for the repository's
// host: no store host, no internet, no module proxy, no OSV bucket.
func TestScanPodReachesTheInClusterForgeAlone(t *testing.T) {
	r := newScanRigWithRepo(t)
	r.Run(func(scanPod) (string, int32) { return scanResultLog(t, `{"results":[]}`, `{"results":[]}`), 0 })
	if _, err := r.Pod.Scan(t.Context(), scanRunOf()); err != nil {
		t.Fatal(err)
	}
	scanSameJSON(t, "the scan pod's policy", r.Egress(r.Pods()[0]),
		scanPolicy("vulnerability-scan", scanForgeRule, scanDNSRule(`{"matchName":"`+scanForgeHost+`"}`)))
}

// The result is the ecosystems of the inventory, each without its release
// and GIT for none, sorted, and a finding for each group of the scan that
// names ids: its first id, the other aliases, its severity, and the fixed
// versions of the vulnerabilities of the group that affect the package, each
// once, with the path inside the repository.
func TestScanReadsTheFindingsAndEcosystemsOutOfTheOsvScannerJSON(t *testing.T) {
	inventory := `{"results":[{"source":{"path":"/tmp/scan/repo/go.mod"},"packages":[{"package":{"name":"a","version":"1","ecosystem":"Go"}},{"package":{"name":"b","version":"1","ecosystem":"Go"}}]},` +
		`{"source":{"path":"/tmp/scan/repo/img"},"packages":[{"package":{"name":"openssl","version":"3","ecosystem":"Debian:12"}},{"package":{"name":"c","version":"abc","ecosystem":""}}]}]}`
	scan := `{"results":[` +
		`{"source":{"path":"/tmp/scan/repo/web/go.mod"},"packages":[` +
		`{"package":{"name":"example.com/m","version":"1.1.0","ecosystem":"Go"},` +
		`"groups":[{"ids":["GO-1","GO-2"],"aliases":["GO-1","CVE-1","GHSA-1"],"max_severity":"7.5"},{"ids":[],"aliases":["CVE-9"]}],` +
		`"vulnerabilities":[` +
		`{"id":"GO-1","affected":[` +
		`{"package":{"ecosystem":"Go","name":"example.com/m"},"ranges":[{"events":[{"introduced":"0"},{"fixed":"1.2.0"}]},{"events":[{"fixed":"1.2.0"},{"fixed":"1.3.0"}]}]},` +
		`{"package":{"ecosystem":"Go","name":"example.com/other"},"ranges":[{"events":[{"fixed":"9.9.9"}]}]},` +
		`{"package":{"ecosystem":"npm","name":"example.com/m"},"ranges":[{"events":[{"fixed":"8.8.8"}]}]}]},` +
		`{"id":"GO-2","affected":[{"package":{"ecosystem":"Go:x","name":"example.com/m"},"ranges":[{"events":[{"fixed":"1.2.5"}]}]}]},` +
		`{"id":"GO-3","affected":[{"package":{"ecosystem":"Go","name":"example.com/m"},"ranges":[{"events":[{"fixed":"7.7.7"}]}]}]}]}]},` +
		`{"source":{"path":"/elsewhere/Dockerfile"},"packages":[` +
		`{"package":{"name":"openssl","version":"3.0.1","ecosystem":"Debian:12"},"groups":[{"ids":["DSA-1"]}],"vulnerabilities":[]}]}]}`
	r := newScanRigWithRepo(t)
	r.Run(func(scanPod) (string, int32) { return scanResultLog(t, inventory, scan), 0 })
	got, err := r.Pod.Scan(t.Context(), scanRunOf())
	if err != nil {
		t.Fatal(err)
	}
	want := factoryd.ScanResult{Ecosystems: []string{"Debian", "GIT", "Go"}, Findings: []factoryd.Finding{
		{Package: factoryd.ScanPackage{Ecosystem: "Go", Name: "example.com/m"}, Version: "1.1.0", Path: "web/go.mod", ID: "GO-1",
			Aliases: []string{"CVE-1", "GHSA-1"}, Severity: "7.5", Fixed: []string{"1.2.0", "1.3.0", "1.2.5"}},
		{Package: factoryd.ScanPackage{Ecosystem: "Debian", Name: "openssl"}, Version: "3.0.1", Path: "/elsewhere/Dockerfile", ID: "DSA-1"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Scan\n got %+v\nwant %+v", got, want)
	}
}

// A pod that fails returns its exit and its last five lines, joined, with
// the run's token and the secrets the scrubber knows taken out.
func TestScanThatFailsSaysHowWithItsLastLinesScrubbed(t *testing.T) {
	r := newScanRigWithRepo(t)
	r.Run(func(p scanPod) (string, int32) {
		return "one\ntwo\nthree\nfour\nfive\nclone with " + p.secret["password"] + " failed\nosv-scanner: no database\n\n", 2
	})
	_, err := r.Pod.Scan(t.Context(), scanRunOf())
	if err == nil {
		t.Fatal("Scan succeeded")
	}
	p := r.Pods()[0]
	if got, want := err.Error(), "the scan pod failed with exit 2: three | four | five | clone with [redacted] failed | osv-scanner: no database"; !strings.HasPrefix(got, want) {
		t.Errorf("err = %q, want it to start %q", got, want)
	}
	if strings.Contains(err.Error(), p.secret["password"]) {
		t.Errorf("the error holds the token: %v", err)
	}
	if left := r.Forge.Tokens(r.Forge.BotUser); len(left) != 0 {
		t.Errorf("tokens left after the failed run: %+v", left)
	}
}

// A pod that ends well with no result between its markers says so.

// A result outside its shape is refused for good, so the workflow does not
// retry it.

// A runner image with no digest is refused before any pod, naming the
// variable that pins it.
func TestScanRefusesARunnerImageWithNoDigest(t *testing.T) {
	r := newScanRigWithRepo(t)
	r.Pod.RunnerImage = "registry.example/runner:latest"
	_, err := r.Pod.Scan(t.Context(), scanRunOf())
	want := `the scan pod's image "registry.example/runner:latest" carries no digest: pin CI_RUNNER_IMAGE as name@sha256:<digest>, which a roll writes`
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %s", err, want)
	}
	if len(r.Pods()) != 0 {
		t.Errorf("pods created: %d", len(r.Pods()))
	}
}

// A URL that does not parse, and an OpenBao with no admin login, fail
// before any pod.
