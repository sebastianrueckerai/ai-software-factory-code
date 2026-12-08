package factoryd

import (
	"archive/zip"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// osvRecords is a database of the Go ecosystem: example.com/m below
// 1.2.0, example.com/m with no fix, and the standard library below
// 1.26.11.
var osvRecords = map[string]string{
	"GO-TEST-0001.json": `{"id":"GO-TEST-0001","modified":"2026-01-01T00:00:00Z","aliases":["CVE-TEST-1"],` +
		`"affected":[{"package":{"ecosystem":"Go","name":"example.com/m"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"1.2.0"}]}]}],` +
		`"severity":[{"type":"CVSS_V3","score":"CVSS:3.1/AV:N/AC:L/PR:N/UI:N/S:U/C:N/I:N/A:H"}]}`,
	"GO-TEST-0002.json": `{"id":"GO-TEST-0002","modified":"2026-01-01T00:00:00Z",` +
		`"affected":[{"package":{"ecosystem":"Go","name":"stdlib"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"},{"fixed":"1.26.11"}]}]}]}`,
	"GO-TEST-0003.json": `{"id":"GO-TEST-0003","modified":"2026-01-01T00:00:00Z",` +
		`"affected":[{"package":{"ecosystem":"Go","name":"example.com/m"},"ranges":[{"type":"SEMVER","events":[{"introduced":"0"}]}]}]}`,
}

func osvZip(t *testing.T, records map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for _, name := range slices.Sorted(maps.Keys(records)) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(records[name])); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// The program scans main at the commit against the store's copy of each
// ecosystem it holds, and against no database for one it lacks: main's Go
// module and Go version are found with their fixes, and its npm lockfile
// is inventoried and matched against nothing.
func TestScanProgramScansMainAgainstTheCopy(t *testing.T) {
	for _, tool := range []string{"git", "tar", "base64", "curl", "node", "osv-scanner"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
	db := osvZip(t, osvRecords)
	var asked []string
	store := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = append(asked, r.URL.Path)
		if r.URL.Path != "/v/Go.zip" {
			http.NotFound(w, r)
			return
		}
		w.Write(db)
	}))
	t.Cleanup(store.Close)
	src, in, dir := t.TempDir(), t.TempDir(), t.TempDir()
	git := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", src, "-c", "user.name=t", "-c", "user.email=t@example"}, args...)...).CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	for p, s := range map[string]string{
		"go.mod": "module example.com/app\n\ngo 1.26.0\n\ntoolchain go1.26.10\n\nrequire example.com/m v1.1.0\n",
		// a test's fixture, which no build of main reads
		"internal/x/testdata/old/go.mod": "module example.com/old\n\ngo 1.26.0\n\nrequire example.com/m v1.0.0\n",
		"web/package-lock.json": `{"name":"x","version":"1.0.0","lockfileVersion":3,"requires":true,"packages":{"":{"name":"x","version":"1.0.0","dependencies":{"lodash":"4.17.20"}},` +
			`"node_modules/lodash":{"version":"4.17.20","resolved":"https://registry.npmjs.org/lodash/-/lodash-4.17.20.tgz"}}}`,
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(src, p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(src, p), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	git("add", "-A")
	git("commit", "-q", "-m", "main")
	for name, s := range map[string]string{"held": "Go\n", "password": "tok"} {
		if err := os.WriteFile(filepath.Join(in, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	program := strings.ReplaceAll(strings.ReplaceAll(scanProgram, upstreamSecretDir, in), scanDir, dir)
	cmd := exec.Command("bash", "-c", program)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + t.TempDir(), "HOME=" + t.TempDir(), "REPO_URL=file://" + src, "REPO_COMMIT=" + git("rev-parse", "HEAD"),
		"DATABASE_URL=" + store.URL + "/v", "GIT_CONFIG_NOSYSTEM=1"}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the program: %v: %s", err, out)
	}
	_, rest, _ := strings.Cut(string(out), scanResult+"\n")
	body, _, ok := strings.Cut(rest, scanEnd+"\n")
	if !ok {
		t.Fatalf("no result in %q", out)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(body, "\n", ""))
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeScan(raw, dir)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(got.Findings, func(a, b Finding) int { return strings.Compare(a.Package.Name+a.ID, b.Package.Name+b.ID) })
	m, std := ScanPackage{Ecosystem: "Go", Name: "example.com/m"}, ScanPackage{Ecosystem: "Go", Name: "stdlib"}
	want := ScanResult{Ecosystems: []string{"Go", "npm"}, Findings: []Finding{
		{Package: m, Version: "1.1.0", Path: "go.mod", ID: "GO-TEST-0001", Aliases: []string{"CVE-TEST-1"}, Severity: "7.5", Fixed: []string{"1.2.0"}},
		{Package: m, Version: "1.1.0", Path: "go.mod", ID: "GO-TEST-0003"},
		{Package: std, Version: "1.26.10", Path: "go.mod", ID: "GO-TEST-0002", Fixed: []string{"1.26.11"}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("result %+v\nwant %+v", got, want)
	}
	if !slices.Equal(asked, []string{"/v/Go.zip"}) {
		t.Errorf("the store was asked for %v, want the Go copy alone", asked)
	}
}

// The scan pod runs the CI runner image with a read token of the bot on
// the repository alone, and reaches the in-cluster forge alone: no store
// host, no internet, no write.
func TestScanPodReadsTheRepositoryAndTheStoreAlone(t *testing.T) {
	u := newUpdatePod(t)
	k := podKube(u)
	repo := Repo{Owner: "shop", Name: "shop"}
	var spec, egress map[string]any
	k.run = func(secret map[string]string) (string, int32) {
		for ns := range k.namespaces {
			spec, egress = k.pods[ns+"/"+scanPodName].spec, k.cnps[ns+"/upstream-egress"]
		}
		if secret["held"] != "Go\nnpm\n" || secret["user"] != "factory-agent" || secret["password"] == "" {
			t.Errorf("the pod's Secret = %v", secret)
		}
		entries := map[string]string{"./inventory.json": `{"results":[]}`, "./scan.json": `{"results":[]}`}
		return scanResult + "\n" + tarB64(t, entries, nil) + scanEnd + "\n", 0
	}
	got, err := u.Scan(t.Context(), ScanRun{Repo: repo, URL: "http://forgejo-http.forgejo.svc:3000/shop/shop.git", Commit: "m1",
		Store: "http://forgejo-http.forgejo.svc:3000/api/packages/upstream/generic/osv-database/20261208", DB: Database{Version: "20261208", Ecosystems: []string{"Go", "npm"}}})
	if err != nil || !reflect.DeepEqual(got, ScanResult{}) {
		t.Fatalf("Scan = %+v, %v", got, err)
	}
	minted := tokens(t, u).minted
	if len(minted) != 1 || minted[0].User != "factory-agent" || !slices.Equal(minted[0].Scopes, []string{"read:repository"}) || !slices.Equal(minted[0].Repositories, []Repo{repo}) ||
		!strings.HasPrefix(minted[0].Name, scanTokenPrefix) {
		t.Errorf("minted %+v, want one read token of the bot on %s", minted, repo)
	}
	c := spec["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
	if c["image"] != runnerImage || !reflect.DeepEqual(c["command"], []any{"bash", "-c", scanProgram}) {
		t.Errorf("container %v %v", c["image"], c["command"])
	}
	if env, _ := json.Marshal(c["env"]); string(env) != `[{"name":"REPO_URL","value":"http://forgejo-http.forgejo.svc:3000/shop/shop.git"},{"name":"REPO_COMMIT","value":"m1"},`+
		`{"name":"DATABASE_URL","value":"http://forgejo-http.forgejo.svc:3000/api/packages/upstream/generic/osv-database/20261208"}]` {
		t.Errorf("env %s", env)
	}
	if !reflect.DeepEqual(egress, forgeOnlyEgressSpec(scanPodName, "forgejo-http.forgejo.svc")) {
		t.Errorf("the pod's policy %v", egress)
	}
	raw, _ := json.Marshal(egress)
	for _, no := range []string{"toFQDNs", "toEntities", storeHost, athensHost, databaseHost} {
		if strings.Contains(string(raw), no) {
			t.Errorf("the scan pod reaches %s: %s", no, raw)
		}
	}
}

// The copy pod holds the copy user's package token and reaches OSV's
// bucket and the store alone, says which ecosystems it could not copy,
// and the store keeps the newest databaseKeep copies.
func TestDatabaseCopyCopiesIntoTheDatedCopyAndKeepsTheNewest(t *testing.T) {
	u := newUpstreamPod(t)
	f := tokens(t, u)
	f.database = map[string][]string{}
	for _, v := range []string{"20261130", "20261201", "20261202", "20261203", "20261204", "20261205", "20261206", "20261207"} {
		f.database[v] = []string{"Go.zip"}
	}
	k := podKube(u)
	var egress map[string]any
	k.run = func(secret map[string]string) (string, int32) {
		for ns := range k.namespaces {
			egress = k.cnps[ns+"/upstream-egress"]
		}
		if secret["ecosystems"] != "Go\nnpm\n" || secret["user"] != UpstreamUser {
			t.Errorf("the pod's Secret = %v", secret)
		}
		f.database["20261208"] = []string{"Go.zip"}
		return "copied Go\n" + databaseMissed + "npm\n" + databaseMissed + "Elsewhere\n", 0
	}
	missed, err := u.CopyDatabase(t.Context(), "20261208", []string{"Go", "npm"})
	if err != nil || !slices.Equal(missed, []string{"npm"}) {
		t.Fatalf("CopyDatabase = %v, %v: want npm missed", missed, err)
	}
	minted := f.minted
	if len(minted) != 1 || minted[0].User != UpstreamUser || !slices.Equal(minted[0].Scopes, []string{"write:package"}) || !strings.HasPrefix(minted[0].Name, databaseTokenPrefix) {
		t.Errorf("minted %+v, want one package token of %s", minted, UpstreamUser)
	}
	if !reflect.DeepEqual(egress, databaseEgressSpec(storeHost)) {
		t.Errorf("the pod's policy %v", egress)
	}
	raw, _ := json.Marshal(egress)
	if !strings.Contains(string(raw), `"toFQDNs":[{"matchName":"`+databaseHost+`"}]`) {
		t.Errorf("the copy pod's 443 reaches more or less than OSV's bucket: %s", raw)
	}
	if slices.Sort(f.deleted); !slices.Equal(f.deleted, []string{"20261130", "20261201"}) {
		t.Errorf("deleted %v, want the two oldest of nine", f.deleted)
	}
	db, versions, err := u.Database(t.Context())
	if err != nil || !reflect.DeepEqual(db, Database{Version: "20261208", Ecosystems: []string{"Go"}}) || len(versions) != databaseKeep {
		t.Errorf("Database = %+v %v %v", db, versions, err)
	}
}

// The copy program skips what the copy holds, checks each download as a
// whole zip, and names each ecosystem it could not copy.
func TestDatabaseProgramCopiesWhatTheCopyLacks(t *testing.T) {
	for _, tool := range []string{"curl", "unzip"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
	db := osvZip(t, osvRecords)
	held := map[string][]byte{"/api/packages/upstream/generic/osv-database/20261208/Go.zip": db}
	var put []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPut:
			if u, p, _ := r.BasicAuth(); u != UpstreamUser || p != "tok" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			put = append(put, r.URL.Path)
			w.WriteHeader(http.StatusCreated)
		case held[r.URL.Path] != nil:
			w.Write(held[r.URL.Path])
		case r.URL.Path == "/npm/all.zip":
			w.Write(db)
		case r.URL.Path == "/PyPI/all.zip":
			w.Write([]byte("no zip"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	host := strings.TrimPrefix(srv.URL, "https://")
	in := t.TempDir()
	for name, s := range map[string]string{"ecosystems": "Go\nnpm\nPyPI\n", "user": UpstreamUser, "password": "tok"} {
		if err := os.WriteFile(filepath.Join(in, name), []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	program := strings.ReplaceAll(strings.ReplaceAll(databaseProgram, upstreamSecretDir, in), databaseHost, host)
	cmd := exec.Command("bash", "-c", program)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + t.TempDir(), "HOME=" + t.TempDir(), "UPSTREAM_STORE=" + host + "/upstream", "DATABASE_VERSION=20261208",
		"CURL_CA_BUNDLE=" + caFile(t, srv)}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("the program: %v: %s", err, out)
	}
	if want := "copied npm\n" + databaseMissed + "PyPI\n"; string(out) != want {
		t.Errorf("printed %q, want %q", out, want)
	}
	if !slices.Equal(put, []string{"/api/packages/upstream/generic/osv-database/20261208/npm.zip"}) {
		t.Errorf("put %v, want npm's copy alone", put)
	}
}

func caFile(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	var b bytes.Buffer
	for _, c := range srv.TLS.Certificates {
		for _, der := range c.Certificate {
			if err := pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: der}); err != nil {
				t.Fatal(err)
			}
		}
	}
	p := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(p, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}
