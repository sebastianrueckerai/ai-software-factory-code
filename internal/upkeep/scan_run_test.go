package upkeep_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
)

var scanRepo = kernel.Repo{Owner: "shop", Name: "shop"}

const (
	scanRepoURL  = "http://" + scanForgeHost + ":3000/shop/shop.git"
	scanStoreURL = "http://" + scanForgeHost + ":3000/api/packages/upstream/generic/osv-database/20261208"
)

func scanRunOf() upkeep.ScanRun {
	return upkeep.ScanRun{Repo: scanRepo, URL: scanRepoURL, Commit: "m1", Store: scanStoreURL,
		DB: upkeep.Database{Version: "20261208", Ecosystems: []string{"Go", "npm"}}}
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
	want := upkeep.ScanResult{Ecosystems: []string{"Debian", "GIT", "Go"}, Findings: []upkeep.Finding{
		{Package: upkeep.ScanPackage{Ecosystem: "Go", Name: "example.com/m"}, Version: "1.1.0", Path: "web/go.mod", ID: "GO-1",
			Aliases: []string{"CVE-1", "GHSA-1"}, Severity: "7.5", Fixed: []string{"1.2.0", "1.3.0", "1.2.5"}},
		{Package: upkeep.ScanPackage{Ecosystem: "Debian", Name: "openssl"}, Version: "3.0.1", Path: "/elsewhere/Dockerfile", ID: "DSA-1"},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Scan\n got %+v\nwant %+v", got, want)
	}
}

// A pod that ends well with no result between its markers says so.

// A result outside its shape is refused for good, so the workflow does not
// retry it.

// A URL that does not parse, and an OpenBao with no admin login, fail
// before any pod.

// The scan's configuration is factoryd's alone: the line on the Go version,
// then an entry of osv-scanner for each accepted vulnerability. The result
// names the accepted ones.
func TestScanTellsOsvScannerTheAcceptedVulnerabilities(t *testing.T) {
	run := scanRunOf()
	run.Accepted = []policy.AcceptedVulnerability{
		{ID: "GHSA-1", Reason: `The "retry" is off`, Accepted: "2026-12-30", Until: "2027-03-30"},
		{ID: "GO-2", Reason: `C:\x is not read`, Accepted: "2026-12-30", Until: "2027-01-02"},
	}
	r := newScanRigWithRepo(t)
	r.Run(func(scanPod) (string, int32) { return scanResultLog(t, `{"results":[]}`, `{"results":[]}`), 0 })
	got, err := r.Pod.Scan(t.Context(), run)
	if err != nil || !reflect.DeepEqual(got.Accepted, run.Accepted) {
		t.Fatalf("accepted %+v, %v; want %+v", got.Accepted, err, run.Accepted)
	}
	pod := r.Pods()[0]
	want := "\n[[IgnoredVulns]]\nid = \"GHSA-1\"\neffectiveUntil = 2027-03-30\nreason = \"The \\\"retry\\\" is off\"\n" +
		"\n[[IgnoredVulns]]\nid = \"GO-2\"\neffectiveUntil = 2027-01-02\nreason = \"C:\\\\x is not read\"\n"
	if pod.secret["accepted"] != want {
		t.Errorf("the accepted entries\n%s\nwant\n%s", pod.secret["accepted"], want)
	}
	const line = `{ echo 'ScanGoModVersion = true'; cat "$in/accepted"; } > osv-scanner.toml` + "\n"
	if program := pod.container()["command"].([]any)[2].(string); !strings.Contains(program, line) {
		t.Errorf("the program %s\nwant it to hold %s", program, line)
	}
}

// The database pod writes the store with an account of its own in the team of
// the copies, which goes after the run.
func TestTheDatabasePodWritesWithTheStoreAccountOfItsRun(t *testing.T) {
	r := newScanRig(t)
	r.Pod.Accounts.Sweep(t.Context()) // the next one is due in 10 minutes, unless a run ends
	var during []string
	var login map[string]string
	r.Run(func(p scanPod) (string, int32) {
		during, login = storeAccounts(r.Forge), p.secret
		return "copied Go\n", 0
	})
	if _, err := r.Pod.CopyDatabase(t.Context(), "20261208", []string{"Go"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{login["user"] + " upstream/upstream-copy write:package " + r.Pods()[0].ns}; login["password"] == "" || !slices.Equal(during, want) {
		t.Errorf("store accounts while the pod ran: %q, want %q", during, want)
	}
	r.Pod.Accounts.Sweep(t.Context())
	if left := storeAccounts(r.Forge); len(left) != 0 {
		t.Errorf("store accounts after the run: %q", left)
	}
}
