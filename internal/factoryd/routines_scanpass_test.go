package factoryd

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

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

// The scan starts the update for the fix a unit moves and keeps the
// project's one card on the rest: filed, written again, closed when empty,
// and filed anew after a human's close.
func TestScanPassStartsTheUpdateForAFixAndKeepsOneCardForTheRest(t *testing.T) {
	list := updated{units: []Move{{Group: "go", From: "1.26.10", To: "1.26.11"}, {Group: "node", From: "24", To: "25"}},
		packages: map[string][]ScanPackage{"go": {{Ecosystem: "Go", Name: "stdlib"}}}}
	b := newBumpRun(t, list)
	v := b.r.cfg.Policy()
	v.Tree.Document.Routines = append(v.Tree.Document.Routines, policy.Routine{Name: "vulnerability-scan", Title: "Scan main of every project",
		Files: policy.FilesReport, Pass: policy.PassScan, Schedule: []policy.Trigger{{Cron: "30 4 * * *"}}})
	b.r.cfg.Policy = func() policy.Version { return v }
	text, nt := ScanPackage{Ecosystem: "Go", Name: "golang.org/x/text"}, ScanPackage{Ecosystem: "Go", Name: "golang.org/x/net"}
	fixed := Finding{Package: ScanPackage{Ecosystem: "Go", Name: "stdlib"}, Version: "1.26.10", Path: "go.mod", ID: "GO-2026-1", Severity: "7.5", Fixed: []string{"1.26.11"}}
	two := Finding{Package: text, Version: "0.3.7", Path: "go.mod", ID: "GO-2026-2", Aliases: []string{"CVE-2026-2"}}
	three := Finding{Package: text, Version: "0.3.7", Path: "go.mod", ID: "GO-2026-3", Fixed: []string{"0.3.8"}}
	four := Finding{Package: nt, Version: "0.1.0", Path: "go.mod", ID: "GO-2026-4"}
	u := b.r.Upstream
	f := tokens(t, u)
	f.database = map[string][]string{}
	day := bumpDue.UTC().Format("20060102")
	var held, copied, names []string
	found := []Finding{fixed, two, three, four}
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
		return scanLog(t, []string{"Go"}, found), 0
	}
	in := RoutineRunInput{Routine: "vulnerability-scan", Trigger: "cron", Due: bumpDue}
	run := func() {
		t.Helper()
		if _, err := b.r.RoutineRun(t.Context(), in); err != nil {
			t.Fatal(err)
		}
		in.Due = in.Due.Add(time.Hour)
	}
	card := func(id string, n int, list string) Task {
		t.Helper()
		var cards []Task
		for _, c := range b.store.tasks {
			if c.Source == SourceRoutine && c.Kind == "human" && c.Repository == "sf/"+codeProject {
				cards = append(cards, c)
			}
		}
		if len(cards) != n {
			t.Fatalf("%d scan cards, want %d", len(cards), n)
		}
		c := b.store.tasks[id]
		if id == "" {
			c = cards[0]
		}
		if list != "" && !strings.Contains(c.Objective, list) {
			t.Errorf("card %s reads %q, want the list %q", c.ID, c.Objective, list)
		}
		return c
	}
	run()
	if want := []string{"\n", "Go\n"}; !reflect.DeepEqual(held, want) || !reflect.DeepEqual(copied, []string{"Go\n"}) || !reflect.DeepEqual(names, []string{"|"}) {
		t.Errorf("scans held %q, copied %q, update pods ran %q; want none then Go, Go once, the list alone", held, copied, names)
	}
	update := "The daily scan of main m1 found:\n- GO-2026-1 in Go stdlib 1.26.10, CVSS 7.5, fixed in 1.26.11"
	wantRun := RoutineRunInput{Project: codeProject, Routine: "weekly-bump", Trigger: TriggerScan, Due: bumpDue, Units: []string{"go"}, Found: update}
	if len(b.wf.routineRuns) != 1 || !reflect.DeepEqual(b.wf.routineRuns[0], wantRun) {
		t.Errorf("started %+v, want %+v", b.wf.routineRuns, wantRun)
	}
	first := card("", 1, "Decide what ai-software-factory-code does about 3 known vulnerabilities no update moves\n\n"+
		"```\nDecide what ai-software-factory-code does about 3 known vulnerabilities no update moves\n```\n\n"+
		"Info: The daily scan of main m1 finds these known vulnerabilities, by package:\n\n"+
		"- Go golang.org/x/text 0.3.7: GO-2026-2; GO-2026-3, fixed in 0.3.8\n- Go golang.org/x/net 0.1.0: GO-2026-4\n\n"+
		"No unit of the update's list at main m1 moves the package now.\n\nEach daily scan writes this list again")
	if first.Status != "waiting-agent" || first.SHA != "m1" {
		t.Fatalf("card %+v, want the routine's human card waiting for the project agent", first)
	}
	first.IssueNumber, b.issues.issues = 71, []string{"the filed text"}
	b.store.tasks[first.ID] = first
	found = []Finding{two, four}
	left := "- Go golang.org/x/text 0.3.7: GO-2026-2\n- Go golang.org/x/net 0.1.0: GO-2026-4\n"
	run()
	rewritten := card(first.ID, 1, "Decide what ai-software-factory-code does about 2 known vulnerabilities no update moves\n\n```\nDecide what ai-software-factory-code does about 2 known vulnerabilities no update moves\n```\n\n"+
		"Info: The daily scan of main m1 finds these known vulnerabilities, by package:\n\n"+left+"\nEach daily scan writes this list again")
	if title, _, _ := strings.Cut(rewritten.Objective, "\n\n"); !strings.HasPrefix(b.issues.issues[0], title+"\n\nWhy: ") ||
		!strings.Contains(b.issues.issues[0], "by package:\n\n"+left+"\n") || len(b.issues.closed) != 0 {
		t.Errorf("issue #71 reads %q, closed %v; want the card's new text, open", b.issues.issues[0], b.issues.closed)
	}
	if c, err := b.store.NewestAskCase(t.Context(), first.ID); err != nil || !strings.Contains(fmt.Sprint(b.store.faces[c.ID]["info"]), "by package:\n\n"+left+"\n") {
		t.Errorf("the ask of case %d reads %v, want the new list (%v)", c.ID, b.store.faces[c.ID]["info"], err)
	}
	if err := b.store.EndClosed(t.Context(), first.ID, humanCardWaits, "a human closed it"); err != nil {
		t.Fatal(err)
	}
	run()
	var second Task
	for id, c := range b.store.tasks {
		if id != first.ID && c.Source == SourceRoutine && c.Kind == "human" {
			second = c
		}
	}
	card(second.ID, 2, "about 2 known vulnerabilities no update moves")
	found = nil
	run()
	if got := card(second.ID, 2, ""); got.Status != "done" || len(b.wf.routineRuns) != 1 {
		t.Errorf("the empty scan left card %s %s and %d update runs, want it done and the one run", got.ID, got.Status, len(b.wf.routineRuns))
	}
	closing := "The daily scan of main m1 finds no known vulnerability left that no update moves, so this card closes."
	if events, err := b.store.IntakeEvents(t.Context(), second.ID); err != nil || len(events) != 1 || events[0].Kind != IntakeFactoryClosed || events[0].Body != closing {
		t.Errorf("card %s's close %+v %v, want one factory close saying %q", second.ID, events, err, closing)
	}
}
