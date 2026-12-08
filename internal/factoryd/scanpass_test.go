package factoryd

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// scanLog is what a scan pod prints: the inventory of the ecosystems ecos
// and the scan with each finding of findings, an OSV group and record.
func scanLog(t *testing.T, ecos []string, findings []Finding) string {
	t.Helper()
	type pkg = map[string]any
	inv := []any{}
	for _, e := range ecos {
		inv = append(inv, pkg{"package": pkg{"name": "x", "version": "1", "ecosystem": e}})
	}
	var pkgs []any
	for _, f := range findings {
		events := []any{map[string]string{"introduced": "0"}}
		for _, v := range f.Fixed {
			events = append(events, map[string]string{"fixed": v})
		}
		pkgs = append(pkgs, pkg{
			"package": pkg{"name": f.Package.Name, "version": f.Version, "ecosystem": f.Package.Ecosystem},
			"groups":  []any{pkg{"ids": []string{f.ID}, "aliases": append([]string{f.ID}, f.Aliases...), "max_severity": f.Severity}},
			"vulnerabilities": []any{pkg{"id": f.ID, "affected": []any{pkg{
				"package": pkg{"ecosystem": f.Package.Ecosystem, "name": f.Package.Name}, "ranges": []any{pkg{"events": events}}}}}},
		})
	}
	scan := pkg{"results": []any{}}
	if len(pkgs) > 0 {
		scan = pkg{"results": []any{pkg{"source": pkg{"path": scanDir + "/repo/go.mod"}, "packages": pkgs}}}
	}
	i, _ := json.Marshal(pkg{"results": []any{pkg{"source": pkg{"path": scanDir + "/repo/go.mod"}, "packages": inv}}})
	s, _ := json.Marshal(scan)
	return scanResult + "\n" + tarB64(t, map[string]string{"./inventory.json": string(i), "./scan.json": string(s)}, nil) + scanEnd + "\n"
}

// The scan copies the database of the ecosystem main's inventory names
// into the store's copy of the day, scans main again against it, starts
// the update routine for the unit that moves the fixed package, and files
// one card for the finding no version fixes, which a second run of the
// day does not file again.
func TestScanPassStartsTheUpdateForAFixAndFilesACardForTheRest(t *testing.T) {
	list := updated{units: []Move{{Group: "go", From: "1.26.10", To: "1.26.11"}, {Group: "node", From: "24", To: "25"}},
		packages: map[string][]ScanPackage{"go": {{Ecosystem: "Go", Name: "stdlib"}}}}
	b := newBumpRun(t, list)
	v := b.r.cfg.Policy()
	v.Tree.Document.Routines = append(v.Tree.Document.Routines, policy.Routine{Name: "vulnerability-scan", Title: "Scan main of every project",
		Files: policy.FilesReport, Pass: policy.PassScan, Schedule: []policy.Trigger{{Cron: "30 4 * * *"}}})
	b.r.cfg.Policy = func() policy.Version { return v }
	fixed := Finding{Package: ScanPackage{Ecosystem: "Go", Name: "stdlib"}, Version: "1.26.10", Path: "go.mod", ID: "GO-2026-1", Severity: "7.5", Fixed: []string{"1.26.11"}}
	open := Finding{Package: ScanPackage{Ecosystem: "Go", Name: "golang.org/x/text"}, Version: "0.3.7", Path: "go.mod", ID: "GO-2026-2", Aliases: []string{"CVE-2026-2"}}
	u := b.r.Upstream
	f := tokens(t, u)
	f.database = map[string][]string{}
	day := bumpDue.UTC().Format("20060102")
	var held, copied, names []string
	podKube(u).run = func(secret map[string]string) (string, int32) {
		switch {
		case secret["ecosystems"] != "":
			copied = append(copied, secret["ecosystems"])
			f.mu.Lock()
			f.database[day] = []string{"Go.zip"}
			f.mu.Unlock()
			return "copied Go\n", 0
		case secret["list"] != "":
			names = append(names, secret["apply"]+"|"+secret["names"])
			return updateLog(t, list), 0
		}
		held = append(held, secret["held"])
		if secret["held"] == "\n" {
			return scanLog(t, []string{"Go"}, nil), 0
		}
		return scanLog(t, []string{"Go"}, []Finding{fixed, open}), 0
	}
	in := RoutineRunInput{Routine: "vulnerability-scan", Trigger: "cron", Due: bumpDue}
	res, err := b.r.RoutineRun(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"\n", "Go\n"}; !reflect.DeepEqual(held, want) {
		t.Errorf("the scans held %q, want none, then Go", held)
	}
	if want := []string{"Go\n"}; !reflect.DeepEqual(copied, want) {
		t.Errorf("copied %q, want Go once", copied)
	}
	if want := []string{"|"}; !reflect.DeepEqual(names, want) {
		t.Errorf("the update pods ran apply|names %q, want the list alone", names)
	}
	found := "The daily scan of main m1 found:\n- GO-2026-1 in Go stdlib 1.26.10, CVSS 7.5, fixed in 1.26.11"
	wantRun := RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: TriggerScan, Due: bumpDue, Units: []string{"go"}, Found: found}
	if len(b.wf.routineRuns) != 1 || !reflect.DeepEqual(b.wf.routineRuns[0], wantRun) {
		t.Errorf("started %+v, want %+v", b.wf.routineRuns, wantRun)
	}
	card, ok, err := b.store.Task(t.Context(), scanCardID(codeProject, "GO-2026-2"))
	if err != nil || !ok || card.Kind != "human" || card.Source != SourceRoutine || card.Status != "waiting-agent" || card.SHA != "m1" {
		t.Fatalf("card %+v %v %v, want the routine's human card of GO-2026-2 waiting for the project agent", card, ok, err)
	}
	if _, ok, _ := b.store.Task(t.Context(), scanCardID(codeProject, "GO-2026-1")); ok {
		t.Errorf("the fixed finding filed a card")
	}
	if res.Outcome != "reported" || res.Note != "1 main scanned against database "+day {
		t.Errorf("result %+v", res)
	}
	tasks := len(b.store.tasks)
	in.Trigger = TriggerRunNow
	if _, err := b.r.RoutineRun(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if len(b.store.tasks) != tasks {
		t.Errorf("a second run filed %d cards more", len(b.store.tasks)-tasks)
	}
}
