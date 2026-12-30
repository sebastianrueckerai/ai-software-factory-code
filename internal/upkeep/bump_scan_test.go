package upkeep_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// bumpScanLog is what a scan pod prints: the inventory of the ecosystems
// ecos and the scan with each finding of findings, an OSV group and record.
func bumpScanLog(t *testing.T, ecos []string, findings []upkeep.Finding) string {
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
		group := pkg{"ids": []string{f.ID}, "aliases": append([]string{f.ID}, f.Aliases...), "max_severity": f.Severity}
		if f.Reach != upkeep.ReachUnknown {
			group["experimental_analysis"] = pkg{f.ID: pkg{"called": f.Reach == upkeep.ReachReached, "unimportant": false}}
		}
		pkgs = append(pkgs, pkg{
			"package": pkg{"name": f.Package.Name, "version": f.Version, "ecosystem": f.Package.Ecosystem},
			"groups":  []any{group},
			"vulnerabilities": []any{pkg{"id": f.ID, "affected": []any{pkg{
				"package": pkg{"ecosystem": f.Package.Ecosystem, "name": f.Package.Name}, "ranges": []any{pkg{"events": events}}}}}},
		})
	}
	scan := pkg{"results": []any{}}
	if len(pkgs) > 0 {
		scan = pkg{"results": []any{pkg{"source": pkg{"path": "/tmp/scan/repo/go.mod"}, "packages": pkgs}}}
	}
	i, _ := json.Marshal(pkg{"results": []any{pkg{"source": pkg{"path": "/tmp/scan/repo/go.mod"}, "packages": inv}}})
	s, _ := json.Marshal(scan)
	return "scan: result\n" + bumpTarB64(t, map[string]string{"./inventory.json": string(i), "./scan.json": string(s)}) + "scan: end\n"
}

// The scan starts the update for the fix a unit moves and keeps the
// project's one card on the rest: filed, written again, closed when empty,
// and filed anew after a human's close.
func TestTheScanStartsTheUpdateForAFixAndKeepsOneCardForTheRest(t *testing.T) {
	list := bumpUpdated{units: []upkeep.Move{bumpGoMove, {Group: "node", From: "24", To: "25"}},
		packages: map[string][]upkeep.ScanPackage{"go": {{Ecosystem: "Go", Name: "stdlib"}}}}
	b := newBumpRigTree(t, bumpMain(), func(tree *policy.Tree) {
		tree.Document.Routines = append(tree.Document.Routines, policy.Routine{Name: "vulnerability-scan", Title: "Scan main of every project",
			Files: policy.FilesReport, Pass: policy.PassScan, Schedule: []policy.Trigger{{Cron: "30 4 * * *"}}})
	}, list)
	text, nt := upkeep.ScanPackage{Ecosystem: "Go", Name: "golang.org/x/text"}, upkeep.ScanPackage{Ecosystem: "Go", Name: "golang.org/x/net"}
	fixed := upkeep.Finding{Package: upkeep.ScanPackage{Ecosystem: "Go", Name: "stdlib"}, Version: "1.26.10", Path: "go.mod", ID: "GO-2026-1", Severity: "7.5", Fixed: []string{"1.26.11"}}
	two := upkeep.Finding{Package: text, Version: "0.3.7", Path: "go.mod", ID: "GO-2026-2", Aliases: []string{"CVE-2026-2"}}
	three := upkeep.Finding{Package: text, Version: "0.3.7", Path: "go.mod", ID: "GO-2026-3", Fixed: []string{"0.3.8"}}
	four := upkeep.Finding{Package: nt, Version: "0.1.0", Path: "go.mod", ID: "GO-2026-4"}
	day := bumpDue.UTC().Format("20060102")
	var held, copied, names []string
	found := []upkeep.Finding{fixed, two, three, four}
	b.pod = func(kind string, secret map[string]string) (string, int32) {
		switch kind {
		case "database pod":
			copied = append(copied, secret["ecosystems"])
			b.fj.AddPackageFile("upstream", "generic", "osv-database", day, "Go.zip", "")
			return "copied Go\n", 0
		case "update pod":
			names = append(names, secret["apply"]+"|"+secret["names"])
			return bumpUpdateLog(t, list), 0
		}
		held = append(held, secret["held"])
		if secret["held"] == "\n" {
			return bumpScanLog(t, []string{"Go"}, nil), 0
		}
		return bumpScanLog(t, []string{"Go"}, found), 0
	}
	due := bumpDue
	run := func() {
		t.Helper()
		if _, err := b.runner.RoutineRun(t.Context(), activityio.RoutineRunInput{Routine: "vulnerability-scan", Trigger: "cron", Due: due}); err != nil {
			t.Fatal(err)
		}
		due = due.Add(time.Hour)
	}
	scanCards := func() []kernel.Task {
		return slices.DeleteFunc(bumpCards(t, b), func(c kernel.Task) bool { return c.Source != kernel.SourceRoutine || c.Kind != "human" })
	}
	run()
	if want := []string{"\n", "Go\n"}; !slices.Equal(held, want) || !slices.Equal(copied, []string{"Go\n"}) || !slices.Equal(names, []string{"|"}) {
		t.Errorf("scans held %q, copied %q, update pods ran %q; want none then Go, Go once, the list alone", held, copied, names)
	}
	head := b.bumpMainShort()
	update := "The daily scan of main " + head + " found:\n- GO-2026-1 in Go stdlib 1.26.10, CVSS 7.5, fixed in 1.26.11"
	started := b.wf.routineRuns()
	wantRun := activityio.RoutineRunInput{Project: bumpProject, Routine: "weekly-bump", Trigger: upkeep.TriggerScan, Due: bumpDue, Units: []string{"go"}, Found: update}
	if len(started) != 1 || !started[0].Due.Equal(wantRun.Due) || started[0].Project != wantRun.Project || started[0].Routine != wantRun.Routine ||
		started[0].Trigger != wantRun.Trigger || !slices.Equal(started[0].Units, wantRun.Units) || !slices.Equal(started[0].Needs["go"], []string{"stdlib 1.26.11"}) || started[0].Found != wantRun.Found {
		t.Errorf("started %+v, want %+v", started, wantRun)
	}
	body := func(n int, list string) string {
		return "Decide what ai-software-factory-code does about " + n2s(n) + " known vulnerabilities no update moves\n\n" +
			"```\nDecide what ai-software-factory-code does about " + n2s(n) + " known vulnerabilities no update moves\n```\n\n" +
			"Info: The daily scan of main " + head + " finds these known vulnerabilities, by package:\n\n" + list
	}
	left3 := "- Go golang.org/x/text 0.3.7: GO-2026-2; GO-2026-3, fixed in 0.3.8\n- Go golang.org/x/net 0.1.0: GO-2026-4\n"
	cards := scanCards()
	if len(cards) != 1 || !strings.Contains(cards[0].Objective, body(3, left3)+"\nNo unit of the update's list at main "+head+" moves the package now.\n\nEach daily scan writes this list again") ||
		cards[0].Status != "waiting-agent" || !strings.HasPrefix(cards[0].SHA, head) {
		t.Fatalf("cards %+v, want the routine's human card waiting for the project agent, with the three findings no unit moves", cards)
	}
	first := cards[0]
	// the card was filed without an issue; one that a human's press made is the one the scan writes again
	issue := b.fj.AddIssue(bumpRepo, b.fj.BotUser, "the filed title", "the filed text")
	if _, err := b.store.DB().ExecContext(t.Context(), `UPDATE tasks SET issue_number = $2 WHERE id = $1`, first.ID, issue.Number); err != nil {
		t.Fatal(err)
	}
	first.IssueNumber = issue.Number
	found = []upkeep.Finding{two, four}
	left := "- Go golang.org/x/text 0.3.7: GO-2026-2\n- Go golang.org/x/net 0.1.0: GO-2026-4\n"
	run()
	cards = scanCards()
	if len(cards) != 1 || cards[0].ID != first.ID || !strings.Contains(cards[0].Objective, body(2, left)+"\nEach daily scan writes this list again") {
		t.Fatalf("cards %+v, want the same card written again with the two findings left", cards)
	}
	title, _, _ := strings.Cut(cards[0].Objective, "\n\n")
	if is := b.fj.Issue(bumpRepo, first.IssueNumber); is == nil || is.Title != title || !strings.HasPrefix(is.Body, "Why: ") || !strings.Contains(is.Body, "by package:\n\n"+left+"\n") || is.State == "closed" {
		t.Errorf("issue #%d %+v, want the card's new text, open", first.IssueNumber, is)
	}
	if c, err := b.store.NewestAskCase(t.Context(), first.ID); err != nil || c.ID == 0 {
		t.Errorf("the card's case %+v %v, want one open", c, err)
	}
	if err := b.store.EndClosed(t.Context(), first.ID, []string{"waiting-agent", "waiting-human"}, "a human closed it"); err != nil {
		t.Fatal(err)
	}
	run()
	var second kernel.Task
	for _, c := range scanCards() {
		if c.ID != first.ID {
			second = c
		}
	}
	if len(scanCards()) != 2 || !strings.Contains(second.Objective, "about 2 known vulnerabilities no update moves") {
		t.Fatalf("cards %+v, want a second card for the two findings after a human's close", scanCards())
	}
	found = nil
	run()
	got, _, err := b.store.Task(t.Context(), second.ID)
	if err != nil || got.Status != "done" || len(b.wf.routineRuns()) != 1 {
		t.Errorf("the empty scan left card %s %s and %d update runs (%v), want it done and the one run", got.ID, got.Status, len(b.wf.routineRuns()), err)
	}
	closing := "The daily scan of main " + head + " finds no known vulnerability left that no update moves, so this card closes."
	if events, err := b.store.IntakeEvents(t.Context(), second.ID); err != nil || len(events) != 1 || events[0].Kind != cases.IntakeFactoryClosed || events[0].Body != closing {
		t.Errorf("card %s's close %+v %v, want one factory close saying %q", second.ID, events, err, closing)
	}
}

func n2s(n int) string { return string(rune('0' + n)) }

// A fix whose unit's move to that version the update dropped goes on the
// scan card with the dropped pull request, and starts no update: the
// update failed, and the card is the finding's next step.
func TestAFixWhoseMoveTheUpdateDroppedGoesOnTheCard(t *testing.T) {
	list := bumpUpdated{units: []upkeep.Move{bumpGoMove}, packages: map[string][]upkeep.ScanPackage{"go": {{Ecosystem: "Go", Name: "stdlib"}}}}
	b := newBumpRigTree(t, bumpMain(), func(tree *policy.Tree) {
		tree.Document.Routines = append(tree.Document.Routines, policy.Routine{Name: "vulnerability-scan", Title: "Scan main of every project",
			Files: policy.FilesReport, Pass: policy.PassScan, Schedule: []policy.Trigger{{Cron: "30 4 * * *"}}})
	}, list)
	if _, err := b.store.DB().ExecContext(t.Context(), `INSERT INTO bump_drops (project, routine, grp, version, from_version, run, pr, checks, dropped_at)
		VALUES ($1, 'weekly-bump', 'go', '1.26.11', '1.26.10', 3, 41, '[]', now())`, bumpProject); err != nil {
		t.Fatal(err)
	}
	fixed := upkeep.Finding{Package: upkeep.ScanPackage{Ecosystem: "Go", Name: "stdlib"}, Version: "1.26.10", Path: "go.mod", ID: "GO-2026-1", Fixed: []string{"1.26.11"}}
	day := bumpDue.UTC().Format("20060102")
	b.pod = func(kind string, secret map[string]string) (string, int32) {
		switch kind {
		case "database pod":
			b.fj.AddPackageFile("upstream", "generic", "osv-database", day, "Go.zip", "")
			return "copied Go\n", 0
		case "update pod":
			return bumpUpdateLog(t, list), 0
		}
		if secret["held"] == "\n" {
			return bumpScanLog(t, []string{"Go"}, nil), 0
		}
		return bumpScanLog(t, []string{"Go"}, []upkeep.Finding{fixed}), 0
	}
	if _, err := b.runner.RoutineRun(t.Context(), activityio.RoutineRunInput{Routine: "vulnerability-scan", Trigger: "cron", Due: bumpDue}); err != nil {
		t.Fatal(err)
	}
	if runs := b.wf.routineRuns(); len(runs) != 0 {
		t.Errorf("started %+v, want no update run", runs)
	}
	cards := slices.DeleteFunc(bumpCards(t, b), func(c kernel.Task) bool { return c.Source != kernel.SourceRoutine || c.Kind != "human" })
	want := "- Go stdlib 1.26.10: GO-2026-1, fixed in 1.26.11\n\n" +
		"The update tried to move go to 1.26.11: its card closed without a merge, and pull request #41 says why. Main keeps 1.26.10.\n\nEach daily scan writes this list again"
	if len(cards) != 1 || !strings.Contains(cards[0].Objective, want) {
		t.Fatalf("cards %+v, want one scan card whose finding names the dropped move", cards)
	}
}

// A fix whose unit's move the list could not make goes on the scan card
// with why, and starts no update.
func TestAFixWhoseMoveTheListKeptGoesOnTheCardWithWhy(t *testing.T) {
	kept := upkeep.Move{Group: "golang.org/x/net", From: "v0.63.0", To: "v0.65.0", Why: "go mod tidy: exit status 1: lookup storage.googleapis.com: server misbehaving"}
	pkg := upkeep.ScanPackage{Ecosystem: "Go", Name: "golang.org/x/net"}
	list := bumpUpdated{units: []upkeep.Move{kept}, packages: map[string][]upkeep.ScanPackage{kept.Group: {pkg}}}
	b := newBumpRigTree(t, bumpMain(), func(tree *policy.Tree) {
		tree.Document.Routines = append(tree.Document.Routines, policy.Routine{Name: "vulnerability-scan", Title: "Scan main of every project",
			Files: policy.FilesReport, Pass: policy.PassScan, Schedule: []policy.Trigger{{Cron: "30 4 * * *"}}})
	}, list)
	fixed := upkeep.Finding{Package: pkg, Version: "v0.63.0", Path: "go.mod", ID: "GO-2026-2", Fixed: []string{"0.64.0"}}
	day := bumpDue.UTC().Format("20060102")
	b.pod = func(kind string, secret map[string]string) (string, int32) {
		switch kind {
		case "database pod":
			b.fj.AddPackageFile("upstream", "generic", "osv-database", day, "Go.zip", "")
			return "copied Go\n", 0
		case "update pod":
			return bumpUpdateLog(t, list), 0
		}
		if secret["held"] == "\n" {
			return bumpScanLog(t, []string{"Go"}, nil), 0
		}
		return bumpScanLog(t, []string{"Go"}, []upkeep.Finding{fixed}), 0
	}
	if _, err := b.runner.RoutineRun(t.Context(), activityio.RoutineRunInput{Routine: "vulnerability-scan", Trigger: "cron", Due: bumpDue}); err != nil {
		t.Fatal(err)
	}
	if runs := b.wf.routineRuns(); len(runs) != 0 {
		t.Errorf("started %+v, want no update run", runs)
	}
	cards := slices.DeleteFunc(bumpCards(t, b), func(c kernel.Task) bool { return c.Source != kernel.SourceRoutine || c.Kind != "human" })
	want := "- Go golang.org/x/net v0.63.0: GO-2026-2, fixed in 0.64.0\n\n" +
		"The update's move of golang.org/x/net to v0.65.0 failed: go mod tidy: exit status 1: lookup storage.googleapis.com: server misbehaving. Main keeps v0.63.0.\n\nEach daily scan writes this list again"
	if len(cards) != 1 || !strings.Contains(cards[0].Objective, want) {
		t.Fatalf("cards %+v, want one scan card whose finding names the kept move with why", cards)
	}
}

// A finding a card that has not ended carries files no second card: the
// agent card a hand-over of the scan card filed carries the scan card's
// findings though its agent rewrote its text to name none of them, and a
// finding no card carries gets a card of its own. Once the agent card
// ends with its finding still in main, the next scan puts the finding on
// the open scan card again.
func TestAFindingAnOpenCardCarriesFilesNoSecondCard(t *testing.T) {
	b := newBumpRigTree(t, bumpMain(), func(tree *policy.Tree) {
		tree.Document.Routines = append(tree.Document.Routines, policy.Routine{Name: "vulnerability-scan", Title: "Scan main of every project",
			Files: policy.FilesReport, Pass: policy.PassScan, Schedule: []policy.Trigger{{Cron: "30 4 * * *"}}})
	})
	net := upkeep.ScanPackage{Ecosystem: "Go", Name: "golang.org/x/net"}
	four := upkeep.Finding{Package: net, Version: "0.1.0", Path: "go.mod", ID: "GO-2026-4"}
	five := upkeep.Finding{Package: net, Version: "0.1.0", Path: "go.mod", ID: "GO-2026-5"}
	found := []upkeep.Finding{four}
	day := bumpDue.UTC().Format("20060102")
	b.pod = func(kind string, secret map[string]string) (string, int32) {
		if kind == "database pod" {
			b.fj.AddPackageFile("upstream", "generic", "osv-database", day, "Go.zip", "")
			return "copied Go\n", 0
		}
		if secret["held"] == "\n" {
			return bumpScanLog(t, []string{"Go"}, nil), 0
		}
		return bumpScanLog(t, []string{"Go"}, found), 0
	}
	due := bumpDue
	run := func() {
		t.Helper()
		if _, err := b.runner.RoutineRun(t.Context(), activityio.RoutineRunInput{Routine: "vulnerability-scan", Trigger: "cron", Due: due}); err != nil {
			t.Fatal(err)
		}
		due = due.Add(time.Hour)
	}
	scanCards := func() []kernel.Task {
		return slices.DeleteFunc(bumpCards(t, b), func(c kernel.Task) bool { return c.Source != kernel.SourceRoutine || c.Kind != "human" })
	}
	run()
	cards := scanCards()
	if len(cards) != 1 || !strings.Contains(cards[0].Objective, "GO-2026-4") {
		t.Fatalf("cards %+v, want one scan card listing GO-2026-4", cards)
	}
	agent := kernel.Task{ID: "t-agent", Kind: "agent", Status: "running", Track: policy.TrackDirect, Source: kernel.SourceRoutine, Repository: bumpRepo, RiskClass: "standard",
		Objective: "Build with a patched x/net\n\nThe scan lists a finding in golang.org/x/net; move it to a fixed version.", BudgetEUR: 2}
	if err := b.store.CreateTask(t.Context(), agent); err != nil {
		t.Fatal(err)
	}
	if _, err := b.store.InsertIntakeEvent(t.Context(), kernel.IntakeEvent{TaskID: cards[0].ID, Kind: factoryd.IntakeHandover, Author: "alice", Body: agent.ID}); err != nil {
		t.Fatal(err)
	}
	if err := b.store.TransitionTask(t.Context(), cards[0].ID, cases.HumanCardWaits, "done"); err != nil {
		t.Fatal(err)
	}
	run()
	got, _, err := b.store.Task(t.Context(), agent.ID)
	if n := len(scanCards()); err != nil || n != 1 || got.Status != "running" || got.Objective != agent.Objective {
		t.Fatalf("the scan while the agent card works: %d scan cards, agent card %s %q (%v); want the one done card and the agent card as it was", n, got.Status, got.Objective, err)
	}
	found = []upkeep.Finding{four, five}
	run()
	cards = scanCards()
	if len(cards) != 2 || !strings.Contains(cards[1].Objective, "about 1 known vulnerability no update moves") ||
		!strings.Contains(cards[1].Objective, "GO-2026-5") || strings.Contains(cards[1].Objective, "GO-2026-4") {
		t.Fatalf("the scan of a new finding: cards %+v, want a second card for GO-2026-5 alone", cards)
	}
	if _, err := b.store.DB().ExecContext(t.Context(), `UPDATE tasks SET status = 'failed', finished_at = now() WHERE id = $1`, agent.ID); err != nil {
		t.Fatal(err)
	}
	run()
	again := scanCards()
	if len(again) != 2 || again[1].ID != cards[1].ID || !strings.Contains(again[1].Objective, "about 2 known vulnerabilities no update moves") ||
		!strings.Contains(again[1].Objective, "GO-2026-4") {
		t.Fatalf("the scan after the agent card failed: cards %+v, want the open scan card listing GO-2026-4 and GO-2026-5", again)
	}
}

// bumpScans adds the daily scan to the rig's tree.
func bumpScans(tree *policy.Tree) {
	tree.Document.Routines = append(tree.Document.Routines, policy.Routine{Name: "vulnerability-scan", Title: "Scan main of every project",
		Files: policy.FilesReport, Pass: policy.PassScan, Schedule: []policy.Trigger{{Cron: "30 4 * * *"}}})
}

// bumpScanCards are the project's scan cards.
func bumpScanCards(t *testing.T, b *bumpRig) []kernel.Task {
	t.Helper()
	return slices.DeleteFunc(bumpCards(t, b), func(c kernel.Task) bool { return c.Source != kernel.SourceRoutine || c.Kind != "human" })
}

// A package that one unit moves and that another unit's failed move names too
// is the first unit's to move: the scan starts the update and files no card.
func TestAMoveTheUpdateCanMakeCountsBeforeAFailedOne(t *testing.T) {
	pkg := upkeep.ScanPackage{Ecosystem: "Go", Name: "golang.org/x/net"}
	moves := upkeep.Move{Group: "google.golang.org/grpc", From: "v1.84.0", To: "v1.85.0"}
	kept := upkeep.Move{Group: "golang.org/x/net", From: "v0.63.0", To: "v0.65.0", Why: "go mod tidy: exit status 1"}
	list := bumpUpdated{units: []upkeep.Move{moves, kept}, packages: map[string][]upkeep.ScanPackage{moves.Group: {pkg}, kept.Group: {pkg}}}
	b := newBumpRigTree(t, bumpMain(), bumpScans, list)
	day := bumpDue.UTC().Format("20060102")
	b.pod = func(kind string, secret map[string]string) (string, int32) {
		switch kind {
		case "database pod":
			b.fj.AddPackageFile("upstream", "generic", "osv-database", day, "Go.zip", "")
			return "copied Go\n", 0
		case "update pod":
			return bumpUpdateLog(t, list), 0
		}
		if secret["held"] == "\n" {
			return bumpScanLog(t, []string{"Go"}, nil), 0
		}
		return bumpScanLog(t, []string{"Go"}, []upkeep.Finding{{Package: pkg, Version: "v0.63.0", Path: "go.mod", ID: "GO-2026-2", Fixed: []string{"0.64.0"}}}), 0
	}
	if _, err := b.runner.RoutineRun(t.Context(), activityio.RoutineRunInput{Routine: "vulnerability-scan", Trigger: "cron", Due: bumpDue}); err != nil {
		t.Fatal(err)
	}
	runs := b.wf.routineRuns()
	if len(runs) != 1 || !slices.Equal(runs[0].Units, []string{moves.Group}) || !slices.Equal(runs[0].Needs[moves.Group], []string{"golang.org/x/net 0.64.0"}) {
		t.Errorf("started %+v, want one update run for %s", runs, moves.Group)
	}
	if cards := bumpScanCards(t, b); len(cards) != 0 {
		t.Errorf("cards %+v, want none", cards)
	}
}

// An accepted vulnerability stands on the card and in the run's words apart
// from the open findings, keeps no card open, and is a finding again from
// the day its acceptance ends.
func TestAnAcceptedVulnerabilityKeepsNoCardOpenUntilItsDay(t *testing.T) {
	b := newBumpRigTree(t, bumpMain(), func(tree *policy.Tree) {
		bumpScans(tree)
		p := tree.Projects[bumpProject]
		p.AcceptedVulnerabilities = []policy.AcceptedVulnerability{{ID: "GO-2026-4", Reason: "The code never retries", Accepted: "2026-03-01", Until: "2026-03-12"}}
		tree.Projects[bumpProject] = p
	})
	pkg := upkeep.ScanPackage{Ecosystem: "Go", Name: "golang.org/x/net"}
	four := upkeep.Finding{Package: pkg, Version: "0.1.0", Path: "go.mod", ID: "GO-2026-4"}
	five := upkeep.Finding{Package: pkg, Version: "0.1.0", Path: "go.mod", ID: "GO-2026-5"}
	due, found := bumpDue, []upkeep.Finding{four, five}
	b.pod = func(kind string, secret map[string]string) (string, int32) {
		if kind == "database pod" {
			b.fj.AddPackageFile("upstream", "generic", "osv-database", due.Format("20060102"), "Go.zip", "")
			return "copied Go\n", 0
		}
		if secret["held"] == "\n" {
			return bumpScanLog(t, []string{"Go"}, nil), 0
		}
		// osv-scanner leaves out what its configuration ignores
		open := slices.DeleteFunc(slices.Clone(found), func(f upkeep.Finding) bool { return strings.Contains(secret["accepted"], `id = "`+f.ID+`"`) })
		return bumpScanLog(t, []string{"Go"}, open), 0
	}
	run := func(at time.Time) upkeep.RoutineRunResult {
		t.Helper()
		due = at
		res, err := b.runner.RoutineRun(t.Context(), activityio.RoutineRunInput{Routine: "vulnerability-scan", Trigger: "cron", Due: at})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	const words = "GO-2026-4, accepted until 2026-03-12: The code never retries"
	// the fixture's other project has no repository in the fake forge
	const unscanned = "; Not scanned: ai-software-factory-infra: GET /api/v1/repos/sf/ai-software-factory-infra/branches/main: forgejo: not found"
	const note = "1 main scanned against database 20260311" + unscanned + "; " + bumpProject + ": " + words
	if res := run(bumpDue); res.Note != note {
		t.Errorf("the run's note %q, want %q", res.Note, note)
	}
	cards := bumpScanCards(t, b)
	if len(cards) != 1 || !strings.Contains(cards[0].Objective, "about 1 known vulnerability no update moves") ||
		!strings.Contains(cards[0].Objective, "by package:\n\n- Go golang.org/x/net 0.1.0: GO-2026-5\n\nEach daily scan") ||
		!strings.Contains(cards[0].Objective, "\n\nNot in the list, since the project's file accepts them:\n\n- "+words+"\n\n") {
		t.Fatalf("cards %+v, want one that lists GO-2026-5 and names GO-2026-4 as accepted", cards)
	}
	found = []upkeep.Finding{four}
	run(bumpDue.Add(time.Hour))
	if got, _, err := b.store.Task(t.Context(), cards[0].ID); err != nil || got.Status != "done" {
		t.Fatalf("the card is %s (%v) with the accepted vulnerability alone left, want done", got.Status, err)
	}
	if events, err := b.store.IntakeEvents(t.Context(), cards[0].ID); err != nil || len(events) != 1 || !strings.HasSuffix(events[0].Body, "so this card closes. Not counted, since the project's file accepts them: "+words) {
		t.Errorf("the card's close %+v %v, want it to name the accepted vulnerability", events, err)
	}
	if res := run(bumpDue.Add(24 * time.Hour)); res.Note != "1 main scanned against database 20260312"+unscanned {
		t.Errorf("the run's note on 2026-03-12: %q, want no accepted vulnerability", res.Note)
	}
	cards = bumpScanCards(t, b)
	if len(cards) != 2 || !strings.Contains(cards[1].Objective, "- Go golang.org/x/net 0.1.0: GO-2026-4\n") || strings.Contains(cards[1].Objective, "accepted until") {
		t.Fatalf("cards %+v, want a second card that lists GO-2026-4 as open", cards)
	}
}

// A main whose second scan, against the ecosystem copied for it, fails has no
// result: its open card stays as it is.
func TestAFailedSecondScanLeavesTheCardAsItIs(t *testing.T) {
	b := newBumpRigTree(t, bumpMain(), bumpScans)
	day := bumpDue.UTC().Format("20060102")
	ecos := []string{"Go"}
	b.pod = func(kind string, secret map[string]string) (string, int32) {
		if kind == "database pod" {
			eco := ecos[len(ecos)-1]
			b.fj.AddPackageFile("upstream", "generic", "osv-database", day, eco+".zip", "")
			return "copied " + eco + "\n", 0
		}
		if strings.Contains(secret["held"], "npm") {
			return "osv-scanner exited 2\n", 2
		}
		if secret["held"] == "\n" {
			return bumpScanLog(t, ecos, nil), 0
		}
		return bumpScanLog(t, ecos, []upkeep.Finding{{Package: upkeep.ScanPackage{Ecosystem: "Go", Name: "golang.org/x/net"}, Version: "0.1.0", Path: "go.mod", ID: "GO-2026-4"}}), 0
	}
	for i := range 2 {
		if _, err := b.runner.RoutineRun(t.Context(), activityio.RoutineRunInput{Routine: "vulnerability-scan", Trigger: "cron", Due: bumpDue.Add(time.Duration(i) * time.Hour)}); err != nil {
			t.Fatal(err)
		}
		cards := bumpScanCards(t, b)
		if len(cards) != 1 || cards[0].Status != "waiting-agent" || !strings.Contains(cards[0].Objective, "GO-2026-4") {
			t.Fatalf("after scan %d: cards %+v, want the one open card on GO-2026-4", i+1, cards)
		}
		ecos = []string{"Go", "npm"}
	}
}

// No agent of a project whose models are scripted can answer a scan card, so
// the scan leaves its main alone and the run's note names it. The fixture's
// other project has no repository in the fake forge.
func TestTheScanLeavesOutAProjectWhoseModelsAreScripted(t *testing.T) {
	b := newBumpRigTree(t, bumpMain(), func(tree *policy.Tree) {
		bumpScans(tree)
		p := tree.Projects[bumpProject]
		p.ModelAliasTarget = policy.AliasTargetScripted
		tree.Projects[bumpProject] = p
	})
	b.pod = func(kind string, _ map[string]string) (string, int32) {
		t.Errorf("a pod ran: %s", kind)
		return "", 1
	}
	got, err := b.runner.RoutineRun(t.Context(), activityio.RoutineRunInput{Routine: "vulnerability-scan", Trigger: "cron", Due: bumpDue})
	want := "0 mains scanned against database " + bumpDue.UTC().Format("20060102") +
		"; Not scanned: ai-software-factory-infra: GET /api/v1/repos/sf/ai-software-factory-infra/branches/main: forgejo: not found" +
		"; not scanned, as their models are scripted: " + bumpProject
	if err != nil || got.Note != want {
		t.Errorf("the run ended %+v, %v; want the note %q", got, err, want)
	}
	if cards := bumpCards(t, b); len(cards) != 0 || len(b.wf.routineRuns()) != 0 {
		t.Errorf("cards %+v, update runs %+v; want none", cards, b.wf.routineRuns())
	}
}
