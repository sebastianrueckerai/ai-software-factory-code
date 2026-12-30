package upkeep

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/chain"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// The scan pod and the database copy pod: their names, the prefixes of
// their tokens' names, the markers of the scan's result and of a copy's
// finding, the store's package of the database copies, the host the copy
// downloads from, and how many copies the store keeps.
const (
	scanPodName         = "vulnerability-scan"
	scanTokenPrefix     = "vulnerability-scan-"
	scanResult          = "scan: result"
	scanEnd             = "scan: end"
	scanDir             = "/tmp/scan"
	databasePodName     = "database-copy"
	databaseTokenPrefix = "database-copy-"
	databaseMissed      = "database: not copied: "
	databasePackage     = "osv-database"
	databaseHost        = "osv-vulnerabilities.storage.googleapis.com"
	databaseKeep        = 7
)

// How long a scan pod and a database copy pod may run: within
// upstreamDeadline, which bounds every run the sweep leaves alone.
var (
	scanDeadline     = 10 * time.Minute
	databaseDeadline = 20 * time.Minute
)

// ecosystemName is the shape of an OSV ecosystem a copy holds, such as Go,
// npm or crates.io: the name of its file in the store.
var ecosystemName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// scanProgram is the scan pod's program: the project's main at
// REPO_COMMIT, an inventory of its packages, the store's copy of the
// database of each ecosystem the inventory names that the file held lists,
// an empty database for each other one, and the scan against them. Both
// runs scan every lockfile under the repository but those under a
// testdata directory, a test's fixtures, which no build reads. They run
// offline, with no call analysis (the pod of a project that turns it on has
// the flag turned, see Scan), and take the Go version of go.mod's
// toolchain line. They leave out the vulnerabilities the file accepted
// names, and no file of the repository can leave out one. The result
// is a gzipped tar in base64 between two marker lines: the inventory
// (inventory.json) and the scan (scan.json), osv-scanner's JSON. The bot's
// read token reaches git alone.
const scanProgram = `set -euo pipefail
in=` + upstreamSecretDir + `
mkdir -p ` + scanDir + ` && cd ` + scanDir + `
auth=$(printf 'x-access-token:%s' "$(cat "$in/password")" | base64 -w0)
g() { GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0=http.extraHeader GIT_CONFIG_VALUE_0="Authorization: Basic $auth" git "$@"; }
git init -q repo
g -C repo fetch -q --depth 1 --no-tags "$REPO_URL" "$REPO_COMMIT"
git -C repo checkout -q --detach FETCH_HEAD
unset auth
{ echo 'ScanGoModVersion = true'; cat "$in/accepted"; } > osv-scanner.toml
mkdir -p out db/osv-scalibr
scan() { osv-scanner scan source -r --offline --no-call-analysis=go --allow-no-lockfiles --x-exclude 'g:**/testdata' --config osv-scanner.toml --format json "$@" repo; }
scan --all-packages --x-disable-plugins vulnmatch/osvlocal > out/inventory.json
node -e 'const s = new Set(); for (const r of JSON.parse(require("fs").readFileSync(0, "utf8")).results ?? []) for (const p of r.packages ?? []) s.add((p.package.ecosystem || "GIT").split(":")[0]); for (const e of s) console.log(e)' < out/inventory.json > ecosystems
while read -r eco; do
  case "$eco" in '' | *[!A-Za-z0-9._-]*) continue ;; esac
  mkdir -p "db/osv-scalibr/$eco"
  if grep -qxF "$eco" "$in/held"; then
    curl -gfsS --retry 3 -o "db/osv-scalibr/$eco/all.zip" "$DATABASE_URL/$eco.zip"
  else
    { printf 'PK\005\006'; head -c 18 /dev/zero; } > "db/osv-scalibr/$eco/all.zip"
  fi
done < ecosystems
status=0
OSV_SCANNER_LOCAL_DB_CACHE_DIRECTORY=$PWD/db scan > out/scan.json || status=$?
if [ "$status" -gt 1 ]; then
  echo "osv-scanner exited $status" >&2
  exit "$status"
fi
echo "` + scanResult + `"
tar -czf - -C out . | base64 -w 76
echo "` + scanEnd + `"
`

// databaseProgram is the database copy pod's program: for each ecosystem
// the file ecosystems lists that the store's copy DATABASE_VERSION lacks,
// OSV's database of it, checked as a whole zip, into that copy as
// <ecosystem>.zip. Each one it could not copy is a line led by
// databaseMissed.
var databaseProgram = `set -euo pipefail
in=` + upstreamSecretDir + `
cd "$(mktemp -d)"
login=$(cat "$in/user"):$(cat "$in/password")
copy=https://${UPSTREAM_STORE%%/*}/api/packages/${UPSTREAM_STORE#*/}/generic/` + databasePackage + `/$DATABASE_VERSION
while read -r eco; do
  [ -n "$eco" ] || continue
  if curl -gfsS -o /dev/null -u "$login" "$copy/$eco.zip"; then
    continue
  fi
  if curl -gfsSL --retry 5 -o all.zip "https://` + databaseHost + `/$eco/all.zip" && unzip -tq all.zip > /dev/null \
    && curl -gfsS -o /dev/null -u "$login" -X PUT --upload-file all.zip "$copy/$eco.zip"; then
    echo "copied $eco"
  else
    echo "` + databaseMissed + `$eco"
  fi
  rm -f all.zip
done < "$in/ecosystems"
`

// Database is a dated copy of OSV's database in the store: its version, the
// day it was made as yyyymmdd in UTC, and the ecosystems it holds. The zero
// Database is no copy.
type Database struct {
	Version    string
	Ecosystems []string
}

// ScanRun is one scan of a project's main: the repository, its clone URL,
// main's commit, and the base URL of the copy it scans against, which
// holds the database of each ecosystem db names. With CallAnalysis the scan
// follows the calls into the dependencies and its pod reaches the module
// proxy. The scan finds none of Accepted.
type ScanRun struct {
	Repo         kernel.Repo
	URL          string
	Commit       string
	Store        string
	DB           Database
	CallAnalysis bool
	Accepted     []policy.AcceptedVulnerability
}

// ScanResult is what a scan pod hands back: the ecosystems of main's
// packages, the vulnerabilities found in them and the accepted ones it left
// out, the run's. Note is a line for the scan's card, empty for none.
type ScanResult struct {
	Ecosystems []string
	Findings   []Finding
	Accepted   []policy.AcceptedVulnerability
	Note       string
}

// Reach is whether a project's code reaches the vulnerable function of a
// finding, as the call analysis says; unknown when none ran.
type Reach int

const (
	ReachUnknown Reach = iota
	ReachReached
	ReachNotReached
)

// Finding is one vulnerability in one package of a project's main: the
// package as OSV names it, its version, the lockfile that pins it by its
// path in the repository, the vulnerability's OSV ID and its other IDs,
// the highest CVSS score the database gives it ("" for none), the versions
// the database names as fixed, none when no fix exists, and whether the
// code reaches it.
type Finding struct {
	Package  ScanPackage
	Version  string
	Path     string
	ID       string
	Aliases  []string
	Severity string
	Fixed    []string
	Reach    Reach
}

// Database is the store's newest copy of OSV's database, the zero Database
// when it holds none, and the versions of every copy, newest first.
func (u *UpstreamPod) Database(ctx context.Context) (Database, []string, error) {
	admin, err := forge.AdminLogin(ctx, u.OpenBao)
	if err != nil {
		return Database{}, nil, u.scrubbed(err, "")
	}
	pkgs, err := u.Forgejo.AdminPackages(ctx, admin, upstreamOrg, databasePackage)
	if err != nil {
		return Database{}, nil, fmt.Errorf("the store's database copies: %w", err)
	}
	var versions []string
	for _, p := range pkgs {
		if p.Type == "generic" && p.Name == databasePackage {
			versions = append(versions, p.Version)
		}
	}
	slices.Sort(versions)
	slices.Reverse(versions)
	if len(versions) == 0 {
		return Database{}, nil, nil
	}
	files, err := u.Forgejo.AdminPackageFiles(ctx, admin, upstreamOrg, forge.PackageVersion{Type: "generic", Name: databasePackage, Version: versions[0]})
	if err != nil {
		return Database{}, nil, fmt.Errorf("the files of the database copy %s: %w", versions[0], err)
	}
	db := Database{Version: versions[0]}
	for _, f := range files {
		if eco, ok := strings.CutSuffix(f, ".zip"); ok && ecosystemName.MatchString(eco) {
			db.Ecosystems = append(db.Ecosystems, eco)
		}
	}
	slices.Sort(db.Ecosystems)
	return db, versions, nil
}

// CopyDatabase copies OSV's database of each of ecosystems that the
// store's copy version lacks into it, in a pod of its own, and returns the
// ecosystems it could not copy. The pod holds a package token of the store
// and reaches OSV's bucket and the store alone.
func (u *UpstreamPod) CopyDatabase(ctx context.Context, version string, ecosystems []string) ([]string, error) {
	admin, err := forge.AdminLogin(ctx, u.OpenBao)
	if err == nil {
		err = u.ensureUser(ctx, admin)
	}
	if err != nil {
		return nil, u.scrubbed(err, "")
	}
	var missed []string
	job := podRun{pod: databasePodName, container: "copy", image: u.RunnerImage, imageEnv: "CI_RUNNER_IMAGE", program: databaseProgram,
		files: map[string][]byte{"ecosystems": []byte(strings.Join(ecosystems, "\n") + "\n")},
		login: &podLogin{user: UpstreamUser, prefix: databaseTokenPrefix, scopes: []string{"write:package"}}, egress: databaseEgressSpec(u.StoreHost),
		env: []any{
			map[string]any{"name": "UPSTREAM_STORE", "value": u.StoreHost + "/" + upstreamOrg},
			map[string]any{"name": "DATABASE_VERSION", "value": version},
		},
		deadline: databaseDeadline}
	token, err := u.run(ctx, job, admin, func(ns, phase string, exit int32) error {
		log, err := u.wholeLog(ctx, ns, job, phase, exit)
		if err != nil {
			return err
		}
		if phase != "Succeeded" {
			return fmt.Errorf("the database copy pod %s with exit %d: %s%s", strings.ToLower(phase), exit,
				strings.Join(factoryd.LastLines(log, upstreamReasonLines), " | "), u.state(ctx, ns, databasePodName))
		}
		for _, l := range strings.Split(log, "\n") {
			if eco, ok := strings.CutPrefix(l, databaseMissed); ok && slices.Contains(ecosystems, eco) {
				missed = append(missed, eco)
			}
		}
		return nil
	})
	if err = u.scrubbed(err, token); err != nil {
		return nil, err
	}
	if err := u.pruneDatabase(ctx, admin, version); err != nil {
		return missed, err
	}
	return missed, nil
}

// pruneDatabase deletes every copy of the database but the newest
// databaseKeep, which hold version.
func (u *UpstreamPod) pruneDatabase(ctx context.Context, admin forge.AdminAuth, version string) error {
	_, versions, err := u.Database(ctx)
	if err != nil {
		return err
	}
	if len(versions) <= databaseKeep {
		return nil
	}
	keep := versions[:databaseKeep]
	_, err = u.Forgejo.AdminDeletePackages(ctx, admin, upstreamOrg, databasePackage, func(p forge.PackageVersion) bool {
		return p.Type == "generic" && p.Name == databasePackage && p.Version != version && !slices.Contains(keep, p.Version)
	})
	return err
}

// Scan runs osv-scanner over run's main against the store's copy, with no
// model. The pod holds a read token of the bot on the repository alone,
// minted for the run, and reaches the in-cluster forge alone: the
// repository and the store's copy. A run that fails returns the pod's exit
// and its last log lines, scrubbed. A result that breaks its shape is
// refused for good.
func (u *UpstreamPod) Scan(ctx context.Context, run ScanRun) (ScanResult, error) {
	git, err := url.Parse(run.URL)
	if err != nil {
		return ScanResult{}, err
	}
	admin, err := forge.AdminLogin(ctx, u.OpenBao)
	if err != nil {
		return ScanResult{}, u.scrubbed(err, "")
	}
	var raw []byte
	job := podRun{pod: scanPodName, container: "scan", image: u.RunnerImage, imageEnv: "CI_RUNNER_IMAGE", program: scanProgram,
		files:  map[string][]byte{"held": []byte(strings.Join(run.DB.Ecosystems, "\n") + "\n"), "accepted": ignoredVulns(run.Accepted)},
		login:  &podLogin{user: u.Forgejo.BotUser, prefix: scanTokenPrefix, scopes: []string{"read:repository"}, repos: []kernel.Repo{run.Repo}},
		egress: forgeOnlyEgressSpec(scanPodName, git.Hostname()),
		env: []any{
			map[string]any{"name": "REPO_URL", "value": run.URL},
			map[string]any{"name": "REPO_COMMIT", "value": run.Commit},
			map[string]any{"name": "DATABASE_URL", "value": run.Store},
		},
		deadline: scanDeadline}
	if run.CallAnalysis {
		job.program = strings.Replace(scanProgram, "--no-call-analysis=go", "--call-analysis=go", 1)
		job.egress = proxyEgressSpec(scanPodName, git.Hostname())
		job.env = append(job.env, proxyEnv()...)
	}
	token, err := u.run(ctx, job, admin, func(ns, phase string, exit int32) error {
		log, err := u.wholeLog(ctx, ns, job, phase, exit)
		if err != nil {
			return err
		}
		if phase != "Succeeded" {
			return fmt.Errorf("the scan pod %s with exit %d: %s%s", strings.ToLower(phase), exit,
				strings.Join(factoryd.LastLines(log, upstreamReasonLines), " | "), u.state(ctx, ns, scanPodName))
		}
		_, rest, ok := strings.Cut(log, scanResult+"\n")
		body, _, done := strings.Cut(rest, scanEnd+"\n")
		if !ok || !done {
			return errors.New("the scan pod's log holds no result between its marker lines")
		}
		raw, err = base64.StdEncoding.DecodeString(strings.ReplaceAll(body, "\n", ""))
		return err
	})
	if err = u.scrubbed(err, token); err != nil {
		return ScanResult{}, err
	}
	res, err := decodeScan(raw, scanDir)
	if err != nil {
		return ScanResult{}, activityio.TerminalError("%v", err)
	}
	res.Accepted = run.Accepted
	return res, nil
}

// ignoredVulns are accepted as entries of osv-scanner's configuration. An
// entry covers the aliases of its ID too, and ends at the start of its day.
func ignoredVulns(accepted []policy.AcceptedVulnerability) []byte {
	var b strings.Builder
	for _, a := range accepted {
		// a JSON string of one line is a TOML string too
		id, _ := json.Marshal(a.ID)
		reason, _ := json.Marshal(a.Reason)
		fmt.Fprintf(&b, "\n[[IgnoredVulns]]\nid = %s\neffectiveUntil = %s\nreason = %s\n", id, a.Until, reason)
	}
	return []byte(b.String())
}

// osvOutput is the part of osv-scanner's JSON the factory reads.
type osvOutput struct {
	Results []struct {
		Source struct {
			Path string `json:"path"`
		} `json:"source"`
		Packages []struct {
			Package struct {
				Name      string `json:"name"`
				Version   string `json:"version"`
				Ecosystem string `json:"ecosystem"`
			} `json:"package"`
			Groups []struct {
				IDs         []string `json:"ids"`
				Aliases     []string `json:"aliases"`
				MaxSeverity string   `json:"max_severity"`
				Analysis    map[string]struct {
					Called bool `json:"called"`
				} `json:"experimental_analysis"`
			} `json:"groups"`
			Vulnerabilities []struct {
				ID       string `json:"id"`
				Affected []struct {
					Package struct {
						Ecosystem string `json:"ecosystem"`
						Name      string `json:"name"`
					} `json:"package"`
					Ranges []struct {
						Events []map[string]string `json:"events"`
					} `json:"ranges"`
				} `json:"affected"`
			} `json:"vulnerabilities"`
		} `json:"packages"`
	} `json:"results"`
}

// decodeScan reads the scan pod's result, a gzipped tar of osv-scanner's
// inventory and scan of the repository under dir.
func decodeScan(raw []byte, dir string) (ScanResult, error) {
	z, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return ScanResult{}, fmt.Errorf("the scan pod's result: %w", err)
	}
	entries := map[string][]byte{}
	// The byte past updateResultBytes is read by a result too long and never
	// by one within it: a cut at an entry's header reads as the archive's end.
	lr := &io.LimitedReader{R: z, N: updateResultBytes + 1}
	tr := tar.NewReader(lr)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			if lr.N > 0 {
				break
			}
			err = forge.ErrAnswerTooLong
		}
		if err != nil {
			return ScanResult{}, fmt.Errorf("the scan pod's result, at most %d MiB: %w", updateResultBytes>>20, err)
		}
		if h.Typeflag != tar.TypeReg {
			continue
		}
		if entries[path.Clean(h.Name)], err = io.ReadAll(tr); err != nil { // #nosec G110 -- the stream is capped at updateResultBytes (64 MiB) by io.LimitedReader
			return ScanResult{}, fmt.Errorf("the scan pod's result, at most %d MiB: %w", updateResultBytes>>20, err)
		}
	}
	var inventory, scan osvOutput
	for name, v := range map[string]*osvOutput{"inventory.json": &inventory, "scan.json": &scan} {
		if err := json.Unmarshal(entries[name], v); err != nil {
			return ScanResult{}, fmt.Errorf("the scan pod's %s is no osv-scanner JSON: %w", name, err)
		}
	}
	var res ScanResult
	for _, r := range inventory.Results {
		for _, p := range r.Packages {
			if eco := baseEcosystem(p.Package.Ecosystem); !slices.Contains(res.Ecosystems, eco) {
				res.Ecosystems = append(res.Ecosystems, eco)
			}
		}
	}
	slices.Sort(res.Ecosystems)
	for _, r := range scan.Results {
		file := strings.TrimPrefix(r.Source.Path, dir+"/repo/")
		for _, p := range r.Packages {
			pkg := ScanPackage{Ecosystem: baseEcosystem(p.Package.Ecosystem), Name: p.Package.Name}
			for _, g := range p.Groups {
				if len(g.IDs) == 0 {
					continue
				}
				f := Finding{Package: pkg, Version: p.Package.Version, Path: file, ID: g.IDs[0], Severity: g.MaxSeverity}
				if len(g.Analysis) > 0 {
					f.Reach = ReachNotReached
				}
				for _, a := range g.Analysis {
					if a.Called {
						f.Reach = ReachReached
					}
				}
				for _, a := range g.Aliases {
					if a != g.IDs[0] {
						f.Aliases = append(f.Aliases, a)
					}
				}
				for _, v := range p.Vulnerabilities {
					if !slices.Contains(g.IDs, v.ID) {
						continue
					}
					for _, a := range v.Affected {
						if a.Package.Name != pkg.Name || baseEcosystem(a.Package.Ecosystem) != pkg.Ecosystem {
							continue
						}
						for _, rg := range a.Ranges {
							for _, e := range rg.Events {
								if fixed := e["fixed"]; fixed != "" && !slices.Contains(f.Fixed, fixed) {
									f.Fixed = append(f.Fixed, fixed)
								}
							}
						}
					}
				}
				res.Findings = append(res.Findings, f)
			}
		}
	}
	return res, nil
}

// baseEcosystem is an ecosystem without its release, Debian for Debian:12,
// and GIT for none, as osv-scanner names its database.
func baseEcosystem(eco string) string {
	eco, _, _ = strings.Cut(eco, ":")
	if eco == "" {
		return "GIT"
	}
	return eco
}

// forgeOnlyEgressSpec admits pod to the in-cluster forge's HTTP port and
// DNS for gitHost, its name: no store host, no internet.
func forgeOnlyEgressSpec(pod, gitHost string) map[string]any {
	return map[string]any{
		"endpointSelector": map[string]any{
			"matchLabels": map[string]string{"app.kubernetes.io/name": pod},
		},
		"egress": []any{factoryd.ForgejoHTTPEgress(), chain.DNSEgress(chain.MatchNames(gitHost))},
	}
}

// databaseEgressSpec admits the database copy pod to OSV's bucket on 443,
// to the store's public host as the copy pod reaches it, and DNS for both.
func databaseEgressSpec(storeHost string) map[string]any {
	osv := chain.MatchNames(databaseHost)
	return map[string]any{
		"endpointSelector": map[string]any{
			"matchLabels": map[string]string{"app.kubernetes.io/name": databasePodName},
		},
		"egress": []any{factoryd.ForgejoHTTPEgress(), chain.FQDNEgress(osv), chain.EdgeGatewayEgress(), chain.DNSEgress(append(osv, chain.MatchNames(storeHost)...))},
	}
}
