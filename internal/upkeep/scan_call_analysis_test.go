package upkeep_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/worker"
)

const noAnalysis = "--no-call-analysis=go"

// scanOnce runs one scan pod for run and returns the pod it made.
func scanOnce(t *testing.T, run upkeep.ScanRun) (scanPod, *scanRig) {
	t.Helper()
	r := newScanRigWithRepo(t)
	r.Run(func(scanPod) (string, int32) {
		return scanResultLog(t, `{"results":[]}`, `{"results":[]}`), 0
	})
	if _, err := r.Pod.Scan(t.Context(), run); err != nil {
		t.Fatal(err)
	}
	return r.Pods()[0], r
}

func podJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A project that does not turn call analysis on gets today's program, env
// and egress, forge only. One that does gets the same program with the one
// flag turned, the proxy's two variables after the others, and the proxy's
// egress with its name in the DNS rule.
func TestScanPodWithCallAnalysisDiffersOnlyInTheFlagTheEnvAndTheProxyEgress(t *testing.T) {
	off, offRig := scanOnce(t, scanRunOf())
	offProg := off.container()["command"].([]any)[2].(string)
	sum := sha256.Sum256([]byte(offProg))
	if got, want := hex.EncodeToString(sum[:]), "875aeb7b79a106c130782f2ae6e923697e5090b97e44091143071d43264f56a8"; got != want {
		t.Errorf("program sha256 %s, want %s", got, want)
	}
	if !strings.Contains(offProg, noAnalysis) || strings.Contains(offProg, " --call-analysis=go") {
		t.Errorf("program %s", offProg)
	}
	baseEnv := `[{"name":"REPO_URL","value":"` + scanRepoURL + `"},{"name":"REPO_COMMIT","value":"m1"},{"name":"DATABASE_URL","value":"` + scanStoreURL + `"}]`
	if got := podJSON(t, off.container()["env"]); got != baseEnv {
		t.Errorf("env %s, want %s", got, baseEnv)
	}
	forgeOnly := scanPolicy("vulnerability-scan", scanForgeRule, scanDNSRule(`{"matchName":"`+scanForgeHost+`"}`))
	scanSameJSON(t, "the pod's policy", offRig.Egress(off), forgeOnly)

	run := scanRunOf()
	run.CallAnalysis = true
	on, onRig := scanOnce(t, run)
	if got, want := on.container()["command"].([]any)[2].(string), strings.Replace(offProg, noAnalysis, "--call-analysis=go", 1); got != want {
		t.Errorf("program with call analysis\n got %s\nwant %s", got, want)
	}
	wantEnv := strings.TrimSuffix(baseEnv, "]") + `,{"name":"GOPROXY","value":"http://` + worker.AthensHost + `:3000"},{"name":"GOSUMDB","value":"sum.golang.org+033de0ae+Ac4zctda0e5eza+HJyk9SxEdh+s3Ux18htTTAD8OuAn8 http://` + worker.AthensHost + `:3000/sumdb/sum.golang.org"}]`
	if got := podJSON(t, on.container()["env"]); got != wantEnv {
		t.Errorf("env with call analysis\n got %s\nwant %s", got, wantEnv)
	}
	scanSameJSON(t, "the pod's policy with call analysis", onRig.Egress(on),
		scanPolicy("vulnerability-scan", scanForgeRule, scanAthenRule, scanDNSRule(`{"matchName":"`+scanForgeHost+`"},{"matchName":"`+scanAthens+`"}`)))
}

// A group's findings are reached when an analysis of one of its
// vulnerabilities says called, not reached when entries exist and none says
// it, and unknown with no entry.
func TestScanReadsWhetherTheCodeReachesEachFinding(t *testing.T) {
	scan := `{"results":[{"source":{"path":"/tmp/scan/repo/go.mod"},"packages":[{"package":{"name":"m","version":"1","ecosystem":"Go"},"groups":[` +
		`{"ids":["GO-1"],"aliases":["GO-1"],"experimental_analysis":{"GO-1":{"called":true,"unimportant":false}}},` +
		`{"ids":["GO-2"],"aliases":["GO-2"],"experimental_analysis":{"GO-2":{"called":false,"unimportant":false}}},` +
		`{"ids":["GO-3"],"aliases":["GO-3"]},` +
		`{"ids":["GO-4","GO-5"],"aliases":["GO-4","GO-5"],"experimental_analysis":{"GO-4":{"called":false},"GO-5":{"called":true}}}` +
		`],"vulnerabilities":[]}]}]}`
	r := newScanRigWithRepo(t)
	r.Run(func(scanPod) (string, int32) { return scanResultLog(t, `{"results":[]}`, scan), 0 })
	got, err := r.Pod.Scan(t.Context(), scanRunOf())
	if err != nil {
		t.Fatal(err)
	}
	var reach []upkeep.Reach
	for _, f := range got.Findings {
		reach = append(reach, f.Reach)
	}
	if want := []upkeep.Reach{upkeep.ReachReached, upkeep.ReachNotReached, upkeep.ReachUnknown, upkeep.ReachReached}; !slices.Equal(reach, want) {
		t.Errorf("reach %v, want %v", reach, want)
	}
}

// scanOnProject turns call analysis on for the code project of the rig's
// tree.
func scanOnProject(tree *policy.Tree) {
	tree.Document.Routines = append(tree.Document.Routines, policy.Routine{Name: "vulnerability-scan", Title: "Scan main of every project",
		Files: policy.FilesReport, Pass: policy.PassScan, Schedule: []policy.Trigger{{Cron: "30 4 * * *"}}})
	p := tree.Projects[bumpProject]
	p.ScanCallAnalysis = true
	tree.Projects[bumpProject] = p
}

func scanCardObjective(t *testing.T, b *bumpRig, found func(program string) (string, int32)) string {
	t.Helper()
	day := bumpDue.UTC().Format("20060102")
	b.pod = func(kind string, secret map[string]string) (string, int32) {
		switch kind {
		case "database pod":
			b.fj.AddPackageFile("upstream", "generic", "osv-database", day, "Go.zip", "")
			return "copied Go\n", 0
		}
		if secret["held"] == "\n" {
			return bumpScanLog(t, []string{"Go"}, nil), 0
		}
		return found(secret["program"])
	}
	if _, err := b.runner.RoutineRun(t.Context(), activityio.RoutineRunInput{Routine: "vulnerability-scan", Trigger: "cron", Due: bumpDue}); err != nil {
		t.Fatal(err)
	}
	var objective []string
	for _, c := range bumpCards(t, b) {
		if c.Source == kernel.SourceRoutine && c.Kind == "human" {
			objective = append(objective, c.Objective)
		}
	}
	if len(objective) != 1 {
		t.Fatalf("%d scan cards, want 1", len(objective))
	}
	return objective[0]
}

// The card says for each finding whether the code reaches it and lists the
// ones it reaches first, then the unknown, then the ones nothing reaches.
func TestTheScanCardNamesWhatTheCodeReachesAndOrdersByIt(t *testing.T) {
	b := newBumpRigTree(t, bumpMain(), scanOnProject)
	pkg := func(n string) upkeep.ScanPackage {
		return upkeep.ScanPackage{Ecosystem: "Go", Name: "example.com/" + n}
	}
	findings := []upkeep.Finding{
		{Package: pkg("a"), Version: "1.0.0", Path: "go.mod", ID: "GO-1", Reach: upkeep.ReachNotReached},
		{Package: pkg("b"), Version: "1.0.0", Path: "go.mod", ID: "GO-2"},
		{Package: pkg("c"), Version: "1.0.0", Path: "go.mod", ID: "GO-3", Reach: upkeep.ReachReached},
	}
	var programs []string
	got := scanCardObjective(t, b, func(program string) (string, int32) {
		programs = append(programs, program)
		return bumpScanLog(t, []string{"Go"}, findings), 0
	})
	want := "finds these known vulnerabilities, by package:\n\n" +
		"- Go example.com/c 1.0.0: GO-3 (the code reaches it)\n" +
		"- Go example.com/b 1.0.0: GO-2\n" +
		"- Go example.com/a 1.0.0: GO-1 (nothing reaches it)\n"
	if !strings.Contains(got, want) || strings.Contains(got, "Call analysis failed") {
		t.Errorf("card %s\nwant it to hold %s", got, want)
	}
	if len(programs) != 1 || !strings.Contains(programs[0], " --call-analysis=go") {
		t.Errorf("scan programs %q, want one with call analysis", programs)
	}
}

// A call analysis that fails is followed by one scan without it, and the
// card says so, with the last line of the failure, above the list.
func TestAFailedCallAnalysisFallsBackToThePlainScanAndSaysSo(t *testing.T) {
	b := newBumpRigTree(t, bumpMain(), scanOnProject)
	finding := upkeep.Finding{Package: upkeep.ScanPackage{Ecosystem: "Go", Name: "example.com/a"}, Version: "1.0.0", Path: "go.mod", ID: "GO-1"}
	var programs []string
	got := scanCardObjective(t, b, func(program string) (string, int32) {
		programs = append(programs, program)
		if strings.Contains(program, " --call-analysis=go") {
			return "go: downloading example.com/a\nosv-scanner exited 2\n", 2
		}
		return bumpScanLog(t, []string{"Go"}, []upkeep.Finding{finding}), 0
	})
	want := "Call analysis failed for this project: osv-scanner exited 2. The findings below are without it.\n\n" +
		"The daily scan of main "
	list := "finds these known vulnerabilities, by package:\n\n- Go example.com/a 1.0.0: GO-1\n"
	if !strings.Contains(got, want) || !strings.Contains(got, list) {
		t.Errorf("card %s\nwant it to hold %q then %q", got, want, list)
	}
	if len(programs) != 2 || !strings.Contains(programs[0], " --call-analysis=go") || !strings.Contains(programs[1], noAnalysis) {
		t.Errorf("scan programs %q, want one with call analysis, then one without", programs)
	}
}
