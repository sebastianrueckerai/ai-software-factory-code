package upkeep_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

const (
	bumpNodeLine = "node v24.22.3 node-v24.22.3-linux-x64.tar.xz https://nodejs.org/dist/v24.22.3/node-v24.22.3-linux-x64.tar.xz " +
		"4444444444444444444444444444444444444444444444444444444444444444"
	bumpGosecLine = "gosec v2.30.1 gosec_2.30.1_linux_amd64.tar.gz https://github.com/securego/gosec/releases/download/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz " +
		"5e3f43c2a1e3b2f8b0c6d0e4a2a1b3c4d5e6f708192a3b4c5d6e7f8091a2b3c4\n"
	bumpCraneLine = "crane v0.22.2 go-containerregistry_Linux_x86_64.tar.gz https://github.com/google/go-containerregistry/releases/download/v0.22.2/go-containerregistry_Linux_x86_64.tar.gz " +
		"0ab7a1d6932a213aed964ce97666c3077fe691c8606413674a8b3e0b9ec4cda1\n"
	bumpNodePath  = "/api/packages/upstream/generic/node/v24.22.3/node-v24.22.3-linux-x64.tar.xz"
	bumpGosecPath = "/api/packages/upstream/generic/gosec/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz"
	bumpCranePath = "/api/packages/upstream/generic/crane/v0.22.2/go-containerregistry_Linux_x86_64.tar.gz"
	bumpGosecURL  = "https://github.com/securego/gosec/releases/download/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz"
	bumpCraneURL  = "https://github.com/google/go-containerregistry/releases/download/v0.22.2/go-containerregistry_Linux_x86_64.tar.gz"
)

var (
	bumpNodeMove = factoryd.Move{Group: "node v24.22.2", From: "v24.22.2", To: "v24.22.3"}
	bumpGoMove   = factoryd.Move{Group: "go", From: "1.26.10", To: "1.26.11"}
	bumpMoved    = bumpUpdated{
		files: map[string]string{"upstream-files.txt": bumpNodeLine + "\n", "go.mod": "module m\n\ntoolchain go1.26.11\n"},
		units: []factoryd.Move{bumpNodeMove},
		text:  "Moved:\n- node v24.22.2 → v24.22.3\n\nNot resolved, kept as they were:\n- ghcr.io/cloudnative-pg/postgresql:18.7-system-trixie@sha256:6ebb: GET https://ghcr.io/v2/cloudnative-pg/postgresql/tags/list?n=1000: 429 Too Many Requests\n",
	}
	bumpMovedText = "Moved:\n- node v24.22.2 → v24.22.3\n\nNot resolved, kept as they were:\n- ghcr.io/cloudnative-pg/postgresql:18.7-system-trixie@sha256:6ebb: GET hxxps://ghcr[.]io/v2/cloudnative-pg/postgresql/tags/list?n=1000: 429 Too Many Requests"
	// bumpCopyFailed is what main's scripts print when the store takes neither copy.
	bumpCopyFailed = "upstream-files: " + bumpGosecURL + ": the upload failed\n" +
		"upstream-files: " + bumpCraneURL + ": the upload failed\n" +
		"finding: upstream-files: " + bumpGosecURL + ": the upload failed\n" +
		"finding: upstream-files: " + bumpCraneURL + ": the upload failed\n"
)

// The bump runs the project's commands at main in the update pod, copies
// what they add into the store, commits the changed files on the bot's fork
// at the card's branch and opens the pull request, then the card.
func TestTheBumpFilesTheCardOfItsPullRequest(t *testing.T) {
	b := newBumpRig(t, bumpMoved)
	res, err := b.run()
	if err != nil {
		t.Fatal(err)
	}
	card := bumpOnlyCard(t, b)
	// a link to a host the text may not name is defanged; the card's text is
	// the lookup's report alone
	if card.Kind != "agent" || card.Source != kernel.SourceBump || card.PRNumber != 1 || card.IssueNumber != 2 || card.Track != policy.TrackDirect ||
		card.Objective != "Update the fixed versions of outside software every week\n\n"+bumpMovedText {
		t.Fatalf("card %+v", card)
	}
	want := factoryd.RoutineRunResult{Outcome: "filed", Note: "moved node v24.22.2 → v24.22.3", TaskID: card.ID, Issue: 2}
	if res.Bump == nil || res.Outcome != want.Outcome || res.Note != want.Note || res.TaskID != want.TaskID || res.Issue != want.Issue {
		t.Errorf("result %+v, want %+v", res, want)
	}
	if res.Bump != nil && (res.Bump.Card.TaskID != card.ID || res.Bump.Card.Issue != 2 || res.Bump.Card.PR != 1 || !slices.Equal(res.Bump.Card.Moves, bumpMoved.units)) {
		t.Errorf("the loop's card %+v, want the card filed with its pull request and moves", res.Bump.Card)
	}
	summary := "Summary: The factory's update moved 1 unit in this card's pull request. Its checks and review judge it, and no agent works on it. When a check still fails after one re-run, the factory closes the pull request.\n"
	if is := b.fj.Issue(bumpRepo, 2); is == nil || !strings.Contains(is.Body, summary) {
		t.Errorf("issue #2 %+v, want the summary %q", is, summary)
	}
	if !slices.Equal(b.wf.started, []string{card.ID}) {
		t.Errorf("started %v, want the card's run", b.wf.started)
	}
	branch := "factory/" + card.ID
	for path, want := range map[string]string{"upstream-files.txt": bumpMoved.files["upstream-files.txt"], "go.mod": bumpMoved.files["go.mod"], "go.sum": "main's go.sum\n"} {
		if got, ok := b.fj.File(bumpFork, branch, path); !ok || got != want {
			t.Errorf("fork branch %s: %s = %q, %v, want %q", branch, path, got, ok, want)
		}
	}
	pr := bumpPull(t, b, 1)
	if pr.Pull.Head != branch || pr.Pull.HeadRepo != bumpFork || pr.Pull.Base != "main" || pr.Title != "Update the fixed versions of outside software every week" ||
		pr.Body != bumpMovedText+"\n\nCloses #2\n\nOpened by the factory for card #2." {
		t.Errorf("pull request %+v %+v", pr, pr.Pull)
	}
	if len(b.copies) != 1 {
		t.Fatalf("%d copy pods, want one", len(b.copies))
	}
	for key, want := range map[string]string{"upstream-files.txt": bumpMoved.files["upstream-files.txt"], "go.mod": bumpMoved.files["go.mod"],
		"go.sum": "main's go.sum\n", "upstream-copy": "main's scripts/upstream-copy\n", "upstream-files": "main's scripts/upstream-files\n"} {
		if got := b.copies[0][key]; got != want {
			t.Errorf("the copy's %s = %q, want %q", key, got, want)
		}
	}
	// the store answers for the new pin after the copy, before the pull request opens
	if want := []string{"update pod", "copy pod", "HEAD " + bumpNodePath}; !slices.Equal(b.events, want) || b.pullsAtRead[0] {
		t.Errorf("events %q, pull request open at the store's read %v: want the update, the copy and the store's answer, then the pull request", b.events, b.pullsAtRead)
	}
	if len(b.updates) != 1 || b.updates[0]["names"] != "" || b.updates[0]["refused"] != "{}" {
		t.Errorf("update pods %q: want one for every unit with no pin refused", b.updates)
	}
	if runs := bumpRuns(t, b); len(runs) != 1 || runs[0].Outcome != "filed" || runs[0].TaskID != card.ID || runs[0].Note != "moved node v24.22.2 → v24.22.3" {
		t.Errorf("runs %+v: want one filed with the card and the unit it moved in its note", runs)
	}
}

// An update that moves no unit files nothing and copies nothing.
func TestTheBumpWithNoMoveFilesNothing(t *testing.T) {
	b := newBumpRig(t, bumpUpdated{})
	res, err := b.run()
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != "no change" || res.Note != "no unit moved" || res.Bump != nil || res.TaskID != "" {
		t.Errorf("result %+v, want no change", res)
	}
	if cards := bumpCards(t, b); len(cards) != 0 || b.fj.Issue(bumpRepo, 1) != nil || len(b.copies) != 0 {
		t.Errorf("cards %v, copies %v: want nothing filed or copied", cards, b.copies)
	}
}

// A card whose filing fails takes its pull request and branch with it: no
// pull request stands without a card to answer its checks.
func TestTheBumpClosesThePullRequestOfACardItCouldNotFile(t *testing.T) {
	b := newBumpRig(t, bumpMoved)
	b.fj.Fail("POST /api/v1/repos/sf/ai-software-factory-code/issues", 500, `{"message":"down"}`)
	if _, err := b.run(); err == nil {
		t.Fatal("no error")
	}
	if pr := bumpPull(t, b, 1); pr.State != "closed" {
		t.Errorf("pull request %+v, want it closed", pr)
	}
	if branches := b.fj.Branches(bumpFork); slices.ContainsFunc(branches, func(s string) bool { return strings.HasPrefix(s, "factory/") }) {
		t.Errorf("fork branches %v, want the card's branch deleted", branches)
	}
	if cards := bumpCards(t, b); len(cards) != 0 {
		t.Errorf("cards %v, want none", cards)
	}
}

// A workflow file the pod hands back is refused for good: the pod's answer
// is data, and no update changes a workflow directory.
func TestTheUpdateRefusesAWorkflowFile(t *testing.T) {
	res := bumpMoved
	res.files = map[string]string{"upstream-files.txt": bumpMoved.files["upstream-files.txt"], ".forgejo/workflows/pr.yml": "on: push\n"}
	b := newBumpRig(t, res)
	_, err := b.run()
	if !bumpTerminal(err) || !strings.Contains(err.Error(), "the update changed .forgejo/workflows/pr.yml under .forgejo/, which no update changes: the apply command leaves .forgejo/ as it is") {
		t.Errorf("err %v, want the refusal for good", err)
	}
	if b.fj.Issue(bumpRepo, 1) != nil || len(b.copies) != 0 {
		t.Errorf("a pull request or a copy followed the refusal")
	}
}

// A group moves only when the store holds the copy of each new pin. The
// lookup runs again with the refused groups held, and the pull request
// carries the second lookup's files and text and the first copy's findings.
func TestTheBumpHoldsTheGroupsWhoseCopiesTheStoreLacks(t *testing.T) {
	node := bumpMoved.files["upstream-files.txt"]
	first := bumpUpdated{files: map[string]string{"upstream-files.txt": bumpGosecLine + bumpCraneLine + node},
		units: []factoryd.Move{{Group: "gosec v2.30.0", From: "v2.30.0", To: "v2.30.1"}, {Group: "crane v0.22.1", From: "v0.22.1", To: "v0.22.2"}, bumpNodeMove}}
	second := bumpUpdated{files: map[string]string{"upstream-files.txt": node}, units: []factoryd.Move{bumpNodeMove}, text: "Moved:\n- node v24.22.2 → v24.22.3\n"}
	b := newBumpRig(t, first, second)
	b.copyLogs = []string{bumpCopyFailed, ""}
	b.fj.Fail("HEAD "+bumpGosecPath, http.StatusNotFound, "")
	b.fj.Fail("HEAD "+bumpCranePath, http.StatusNotFound, "")
	if _, err := b.run(); err != nil {
		t.Fatal(err)
	}
	refused := []string{"{}", `{"crane/v0.22.2/go-containerregistry_Linux_x86_64.tar.gz":"the copy before the pull request did not make it",` +
		`"gosec/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz":"the copy before the pull request did not make it"}`}
	if got := bumpField(b.updates, "refused"); !slices.Equal(got, refused) {
		t.Errorf("refused %q, want %q: the second lookup refuses the two new pins the store lacks, not node's", got, refused)
	}
	// the three new pins are read in no fixed order
	reads := slices.Clone(b.events[2:5])
	slices.Sort(reads)
	if want := []string{"HEAD " + bumpCranePath, "HEAD " + bumpGosecPath, "HEAD " + bumpNodePath}; !slices.Equal(reads, want) ||
		!slices.Equal(b.events[:2], []string{"update pod", "copy pod"}) || !slices.Equal(b.events[5:], []string{"update pod", "copy pod", "HEAD " + bumpNodePath}) {
		t.Errorf("events %q, want the update, the copy, the three new pins' reads, then the second lookup, copy and node's read", b.events)
	}
	if got := b.copies[1]["upstream-files.txt"]; got != node {
		t.Errorf("the second copy got %q, want the second lookup's list", got)
	}
	pr := bumpPull(t, b, 1)
	head := "Moved:\n- node v24.22.2 → v24.22.3\n\nThe copy into the store before the checks could not copy:\n- upstream-files: hxxps://github[.]com/securego/gosec/releases/download/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz: the upload failed\n" +
		"- upstream-files: hxxps://github[.]com/google/go-containerregistry/releases/download/v0.22."
	if !strings.HasPrefix(pr.Body, head) || strings.Count(pr.Body, "\n- ") != 3 {
		t.Errorf("body %q, want it to start with %q and list the node move and the two findings", pr.Body, head)
	}
	if got, _ := b.fj.File(bumpFork, "factory/"+bumpOnlyCard(t, b).ID, "upstream-files.txt"); got != node {
		t.Errorf("committed %q, want the second lookup's list", got)
	}
}

// When the store lacks the only new pin after the copy, the second run of
// the update moves nothing: the run ends with no change, and its note
// names the refused pin with why and the copy's findings.
func TestTheBumpWhoseOnlyNewPinTheStoreLacksNamesIt(t *testing.T) {
	b := newBumpRig(t, bumpUpdated{files: map[string]string{"upstream-files.txt": bumpGosecLine}, units: []factoryd.Move{{Group: "gosec v2.30.0", From: "v2.30.0", To: "v2.30.1"}}}, bumpUpdated{})
	b.copyLogs = []string{"upstream-files: " + bumpGosecURL + ": the upload failed\nfinding: upstream-files: " + bumpGosecURL + ": the upload failed\n"}
	b.fj.Fail("HEAD "+bumpGosecPath, http.StatusNotFound, "")
	res, err := b.run()
	if err != nil {
		t.Fatal(err)
	}
	note := "no unit moved. The store lacks these new pins after the copy, so their units stay: " +
		"gosec/v2.30.1/gosec_2.30.1_linux_amd64.tar.gz (the copy before the pull request did not make it). " +
		"The copy's findings: upstream-files: " + bumpGosecURL + ": the upload failed."
	if res.Outcome != "no change" || res.Note != note || res.Bump != nil {
		t.Errorf("result %+v, want no change with %q", res, note)
	}
	if runs := bumpRuns(t, b); len(runs) != 1 || runs[0].Outcome != "no change" || runs[0].Note != note {
		t.Errorf("runs %+v: want the record to name the refused pin", runs)
	}
	if b.fj.Issue(bumpRepo, 1) != nil || len(b.updates) != 2 {
		t.Errorf("a pull request opened, or %d lookups ran: want none and two", len(b.updates))
	}
}

// A store that does not answer for a new pin after the copy fails the run
// with its answer, and no pull request opens. The run asks three times, 5
// seconds apart, on its own clock, which no exported name sets.
func TestTheBumpWhoseStoreDoesNotAnswerOpensNothing(t *testing.T) {
	b := newBumpRig(t, bumpMoved)
	b.fj.Fail("/api/packages/upstream/", http.StatusBadGateway, "")
	_, err := b.runInActivity(bumpDue)
	if err == nil || !strings.Contains(err.Error(), "the store did not answer for generic/node/v24.22.3/node-v24.22.3-linux-x64.tar.xz after the copy, in 3 tries: ") {
		t.Errorf("err %v, want the store's answer after 3 tries", err)
	}
	if n := strings.Count(strings.Join(b.events, "\n"), "HEAD "+bumpNodePath); n != 3 || b.fj.Issue(bumpRepo, 1) != nil {
		t.Errorf("%d reads of the store, events %q: want 3 and no pull request", n, b.events)
	}
}

// A copy that fails as a whole moves no pin: the routine's run fails with
// why, and no pull request opens.
func TestTheBumpWhoseCopyFailsOpensNothing(t *testing.T) {
	b := newBumpRig(t, bumpMoved)
	b.copyLogs, b.copyExit = []string{"crane: command not found\n"}, 127
	_, err := b.run()
	if err == nil || !strings.HasPrefix(err.Error(), "the copy into the store before the pull request: the upstream copy pod failed with exit 127") || b.fj.Issue(bumpRepo, 1) != nil {
		t.Errorf("err %v: want the copy's failure and no pull request", err)
	}
}

// A store that lacks a new pin after the copy of each of 2 runs of the
// update moves nothing: the run fails with the pin, why and the copies'
// findings, and no pull request opens.
func TestTheBumpWhoseCopiesKeepFailingOpensNothing(t *testing.T) {
	var results []bumpUpdated
	var logs []string
	for _, v := range []string{"v24.22.3", "v24.22.4"} {
		url := "https://nodejs.org/dist/" + v + "/node-" + v + "-linux-x64.tar.xz"
		results = append(results, bumpUpdated{
			files: map[string]string{"upstream-files.txt": "node " + v + " node-" + v + "-linux-x64.tar.xz " + url + " " + strings.Repeat("a", 64) + "\n"},
			units: []factoryd.Move{{Group: "node v24.22.2", From: "v24.22.2", To: v}}})
		logs = append(logs, "finding: upstream-files: "+url+": the upload failed\n")
	}
	b := newBumpRig(t, results...)
	b.copyLogs = logs
	b.fj.Fail("HEAD /api/packages/upstream/generic/node/v24.22.3/node-v24.22.3-linux-x64.tar.xz", http.StatusNotFound, "")
	b.fj.Fail("HEAD /api/packages/upstream/generic/node/v24.22.4/node-v24.22.4-linux-x64.tar.xz", http.StatusNotFound, "")
	_, err := b.run()
	want := "after the copy into the store of each of 2 runs of the update the store lacks a new pin, so no unit moves: node/v24.22.4/node-v24.22.4-linux-x64.tar.xz (the copy before the pull request did not make it). " +
		"The copy's findings: upstream-files: https://nodejs.org/dist/v24.22.3/node-v24.22.3-linux-x64.tar.xz: the upload failed, upstream-files: https://nodejs.org/dist/v24.22.4/node-v24.22.4-linux-x64.tar.xz: the upload failed"
	if err == nil || !strings.Contains(err.Error(), want) || b.fj.Issue(bumpRepo, 1) != nil || len(b.updates) != 2 {
		t.Errorf("err %v, lookups %d: want %q, no pull request and two lookups", err, len(b.updates), want)
	}
}

// A project whose main holds no upstream-images.txt has nothing in the
// factory's store: its update copies nothing, and the pull request opens
// with the apply's text.
func TestTheUpdateOfAProjectWithoutStoreInputsCopiesNothing(t *testing.T) {
	files := bumpMain()
	delete(files, "upstream-images.txt")
	b := newBumpRigOn(t, files, bumpUpdated{units: []factoryd.Move{{Group: "npm react", From: "19.1.0", To: "19.2.0"}}, files: map[string]string{"web/package.json": "{}\n"}})
	res, err := b.run()
	if err != nil || res.Outcome != "filed" || res.Note != "moved npm react 19.1.0 → 19.2.0" {
		t.Fatalf("result %+v %v", res, err)
	}
	if pr := bumpPull(t, b, 1); len(b.copies) != 0 || pr.Body != "The update moves:\n- npm react 19.1.0 → 19.2.0\n\nCloses #2\n\nOpened by the factory for card #2." {
		t.Errorf("copies %q, pull request body %q: want no copy and the moves as the text", b.copies, pr.Body)
	}
}

// A main with no factory/update.yaml or a broken one stops the run for
// good, with what to change.
func TestTheUpdateWithoutItsFileSaysWhatToAdd(t *testing.T) {
	files := bumpMain()
	delete(files, policy.UpdatePath)
	b := newBumpRigOn(t, files, bumpMoved)
	head := b.fj.Branch(bumpRepo, "main")[:7]
	if _, err := b.run(); !bumpTerminal(err) || !strings.Contains(err.Error(), "main "+head+" of sf/ai-software-factory-code holds no factory/update.yaml, which names the update's list and apply commands") {
		t.Errorf("err %v", err)
	}
	b.fj.Commit(bumpRepo, "main", "a broken file", map[string]string{policy.UpdatePath: "list: [a]\n"})
	head = b.fj.Branch(bumpRepo, "main")[:7]
	if _, err := b.runAt(bumpDue.Add(time.Hour)); !bumpTerminal(err) || !strings.Contains(err.Error(), "factory/update.yaml at main "+head+": update.yaml: apply is a command, 1 to 16 words") {
		t.Errorf("err %v", err)
	}
	if len(b.updates) != 0 {
		t.Errorf("%d update pods, want none", len(b.updates))
	}
}

// A run the scan starts moves the units it names alone, and its card and
// pull request say first what the scan found.
func TestAScanStartedUpdateMovesTheUnitsItNames(t *testing.T) {
	b := newBumpRig(t, bumpUpdated{units: []factoryd.Move{bumpNodeMove, bumpGoMove}, files: bumpMoved.files, text: "Moved go."})
	found := "The daily scan of main " + b.bumpMainShort() + " found GO-2026-1 in Go stdlib 1.26.10, fixed in 1.26.11."
	res, err := b.runner.RoutineRun(t.Context(), factoryd.RoutineRunInput{Project: bumpProject, Routine: "weekly-bump", Trigger: factoryd.TriggerScan, Due: bumpDue,
		Units: []string{"go"}, Found: found})
	if err != nil {
		t.Fatal(err)
	}
	if res.Bump == nil || !slices.Equal(res.Bump.Card.Moves, []factoryd.Move{bumpGoMove}) || !slices.Equal(bumpField(b.updates, "names"), []string{"go\n"}) {
		t.Fatalf("result %+v, names %q: want go alone", res, bumpField(b.updates, "names"))
	}
	if want := found + "\n\nMoved go.\n\nCloses #2\n\nOpened by the factory for card #2."; bumpPull(t, b, 1).Body != want {
		t.Errorf("pull request body %q, want %q", bumpPull(t, b, 1).Body, want)
	}
	if card := bumpOnlyCard(t, b); !strings.HasPrefix(card.Objective, "Update the fixed versions of outside software every week\n\n"+found) {
		t.Errorf("objective %q, want it to start with what the scan found", card.Objective)
	}
}
