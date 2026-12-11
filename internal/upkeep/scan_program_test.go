package upkeep_test

import (
	"archive/zip"
	"bytes"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
)

// scanFakeOsv puts an osv-scanner on PATH that answers the inventory run
// and the scan run with the given JSON and records, in the returned file,
// each run's arguments, the config it was given and the size of each
// database zip it found. The scan run exits with scanExit.
func scanFakeOsv(t *testing.T, inventory, scan string, scanExit int) (path, record string) {
	t.Helper()
	bin, record := t.TempDir(), filepath.Join(t.TempDir(), "record")
	script := `#!/bin/bash
echo "args: $*" >> "$RECORD"
echo "config: $(cat osv-scanner.toml)" >> "$RECORD"
echo "repo: $(ls repo | tr '\n' ' ')" >> "$RECORD"
if [[ " $* " == *" --all-packages "* ]]; then
  cat <<'JSON'
` + inventory + `
JSON
  exit 0
fi
for z in "$OSV_SCANNER_LOCAL_DB_CACHE_DIRECTORY"/osv-scalibr/*/all.zip; do
  [ -f "$z" ] || continue
  echo "db: $(basename "$(dirname "$z")") $(wc -c < "$z")" >> "$RECORD"
done
cat <<'JSON'
` + scan + `
JSON
exit ` + string(rune('0'+scanExit)) + `
`
	if err := os.WriteFile(filepath.Join(bin, "osv-scanner"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return bin + string(os.PathListSeparator) + os.Getenv("PATH"), record
}

// The program fetches main at the commit over git, inventories it offline
// with the config that takes go.mod's toolchain and with testdata excluded,
// fetches the store's copy of each ecosystem of the inventory the held file
// lists and gives each other one an empty database, and scans against them.
// A scan that finds vulnerabilities exits 1 and still hands back its result.
func TestScanProgramFetchesMainAndScansAgainstTheHeldCopiesAlone(t *testing.T) {
	scanNeed(t, "git", "tar", "base64", "curl", "node")
	src, commit := scanGit(t, map[string]string{"go.mod": "module example.com/app\n\ngo 1.26.0\n", "web/package-lock.json": "{}"})
	inventory := `{"results":[{"source":{"path":"` + scanWorkDir + `/repo/go.mod"},"packages":[{"package":{"name":"example.com/m","version":"1.1.0","ecosystem":"Go"}}]},` +
		`{"source":{"path":"` + scanWorkDir + `/repo/web/package-lock.json"},"packages":[{"package":{"name":"lodash","version":"4.17.20","ecosystem":"npm"}}]}]}`
	scan := `{"results":[{"source":{"path":"` + scanWorkDir + `/repo/go.mod"},"packages":[{"package":{"name":"example.com/m","version":"1.1.0","ecosystem":"Go"},` +
		`"groups":[{"ids":["GO-1"],"max_severity":"7.5"}],"vulnerabilities":[{"id":"GO-1","affected":[{"package":{"ecosystem":"Go","name":"example.com/m"},"ranges":[{"events":[{"fixed":"1.2.0"}]}]}]}]}]}]}`
	path, record := scanFakeOsv(t, inventory, scan, 1)
	r := newScanRigWithRepo(t)
	r.Forge.AddPackageFile(scanOrg, "generic", scanPackage, "20261208", "Go.zip", string(scanZip(t, map[string]string{"GO-1.json": "{}"})))
	r.Forge.HoldDownloads(scanOrg)
	var exit int32
	r.Run(func(p scanPod) (string, int32) {
		var out string
		out, exit = scanExec(t, p, func(s string) string { return strings.ReplaceAll(s, scanWorkDir, t.TempDir()) },
			"PATH="+path, "RECORD="+record, "REPO_URL=file://"+src, "REPO_COMMIT="+commit, "DATABASE_URL="+r.Forge.URL+"/api/packages/"+scanOrg+"/generic/"+scanPackage+"/20261208")
		return out, exit
	})
	run := scanRunOf()
	run.DB.Ecosystems = []string{"Go"}
	got, err := r.Pod.Scan(t.Context(), run)
	if err != nil || exit != 0 {
		t.Fatalf("Scan = %+v, %v (program exit %d)", got, err, exit)
	}
	want := factoryd.ScanResult{Ecosystems: []string{"Go", "npm"}, Findings: []factoryd.Finding{
		{Package: factoryd.ScanPackage{Ecosystem: "Go", Name: "example.com/m"}, Version: "1.1.0", Path: "go.mod", ID: "GO-1", Severity: "7.5", Fixed: []string{"1.2.0"}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Scan = %+v\nwant %+v", got, want)
	}
	if want := []string{"GET /api/packages/" + scanOrg + "/generic/" + scanPackage + "/20261208/Go.zip"}; !slices.Equal(scanDownloads(r), want) {
		t.Errorf("the store was asked for %v, want the Go copy alone", scanDownloads(r))
	}
	b, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	const common = "scan source -r --offline --no-call-analysis=go --allow-no-lockfiles --x-exclude g:**/testdata --config osv-scanner.toml --format json"
	wantLines := []string{
		"args: " + common + " --all-packages --x-disable-plugins vulnmatch/osvlocal repo", "config: ScanGoModVersion = true", "repo: go.mod web ",
		"args: " + common + " repo", "config: ScanGoModVersion = true", "repo: go.mod web ",
		"db: Go " + strconv.Itoa(len(scanZip(t, map[string]string{"GO-1.json": "{}"}))), "db: npm 22",
	}
	// the database lines of the scan run come before its args line is read back
	slices.Sort(lines)
	slices.Sort(wantLines)
	if !slices.Equal(lines, wantLines) {
		t.Errorf("the scanner's record\n got %q\nwant %q", lines, wantLines)
	}
}

// A scan that fails for another reason than findings, with an exit above 1,
// fails the pod and says so.

// The copy program skips what the store's copy holds, checks each download
// as a whole zip, uploads each good one into the dated copy under the copy
// user's login, and names each ecosystem it could not copy.
func TestDatabaseProgramCopiesWhatTheCopyLacks(t *testing.T) {
	scanNeed(t, "curl", "unzip")
	db := scanZip(t, map[string]string{"GO-1.json": "{}"})
	held := map[string][]byte{"/api/packages/upstream/generic/osv-database/20261208/Go.zip": db}
	var mu sync.Mutex
	var put []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case r.Method == http.MethodPut:
			if u, p, _ := r.BasicAuth(); u != factoryd.UpstreamUser || p == "" {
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
	r := newScanRig(t)
	r.Run(func(p scanPod) (string, int32) {
		return scanExec(t, p, func(s string) string {
			return strings.ReplaceAll(s, "osv-vulnerabilities.storage.googleapis.com", host)
		},
			"UPSTREAM_STORE="+host+"/upstream", "CURL_CA_BUNDLE="+scanCAFile(t, srv))
	})
	missed, err := r.Pod.CopyDatabase(t.Context(), "20261208", []string{"Go", "npm", "PyPI"})
	if err != nil || !slices.Equal(missed, []string{"PyPI"}) {
		t.Fatalf("CopyDatabase = %v, %v: want PyPI missed", missed, err)
	}
	if want := []string{"/api/packages/upstream/generic/osv-database/20261208/npm.zip"}; !slices.Equal(put, want) {
		t.Errorf("put %v, want npm's copy alone", put)
	}
}

func scanZip(t *testing.T, records map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for name, s := range records {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(s)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func scanCAFile(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	var b bytes.Buffer
	if err := pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw}); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(p, b.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}
