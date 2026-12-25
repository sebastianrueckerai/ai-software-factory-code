package upkeep_test

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/upkeep"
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
	bumpNodeMove = upkeep.Move{Group: "node v24.22.2", From: "v24.22.2", To: "v24.22.3"}
	bumpGoMove   = upkeep.Move{Group: "go", From: "1.26.10", To: "1.26.11"}
	bumpMoved    = bumpUpdated{
		files: map[string]string{"upstream-files.txt": bumpNodeLine + "\n", "go.mod": "module m\n\ntoolchain go1.26.11\n"},
		units: []upkeep.Move{bumpNodeMove},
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
	want := upkeep.RoutineRunResult{Outcome: "filed", Note: "moved node v24.22.2 → v24.22.3", TaskID: card.ID, Issue: 2}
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

// A group moves only when the store holds the copy of each new pin. The
// lookup runs again with the refused groups held, and the pull request
// carries the second lookup's files and text and the first copy's findings.
func TestTheBumpHoldsTheGroupsWhoseCopiesTheStoreLacks(t *testing.T) {
	node := bumpMoved.files["upstream-files.txt"]
	first := bumpUpdated{files: map[string]string{"upstream-files.txt": bumpGosecLine + bumpCraneLine + node},
		units: []upkeep.Move{{Group: "gosec v2.30.0", From: "v2.30.0", To: "v2.30.1"}, {Group: "crane v0.22.1", From: "v0.22.1", To: "v0.22.2"}, bumpNodeMove}}
	second := bumpUpdated{files: map[string]string{"upstream-files.txt": node}, units: []upkeep.Move{bumpNodeMove}, text: "Moved:\n- node v24.22.2 → v24.22.3\n"}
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

// bumpHeld are three lines the update round moves, behind their newest:
// two held lines and Temporal, kept in its minor.
var bumpHeld = []upkeep.Move{{Group: "factory.talos.dev/installer", From: "v1.14.1", To: "v1.14.8"}, {Group: "tofu", From: "v1.12.6", To: "v1.13.11"},
	{Group: "docker.io/temporalio/server", From: "1.32.3", To: "1.34.0"}}

// bumpHeldCards are the code project's human cards.
func bumpHeldCards(t *testing.T, b *bumpRig) []kernel.Task {
	t.Helper()
	var out []kernel.Task
	for _, c := range bumpCards(t, b) {
		if c.Kind == "human" {
			out = append(out, c)
		}
	}
	return out
}

// A unit whose move the list could not make files nothing: the run's note
// names the move with why it stays.
func TestAUnitTheListKeptFilesNoCardAndTheNoteSaysWhy(t *testing.T) {
	kept := upkeep.Move{Group: "golang.org/x/net", From: "v0.63.0", To: "v0.65.0", Why: "go mod tidy: exit status 1: lookup storage.googleapis.com: server misbehaving"}
	b := newBumpRig(t, bumpUpdated{units: []upkeep.Move{kept}, text: "The factory's lookup moved the pins below.\n"})
	res, err := b.run()
	if err != nil {
		t.Fatal(err)
	}
	if want := "no unit moved. The update could not move golang.org/x/net v0.63.0 → v0.65.0: go mod tidy: exit status 1: lookup storage.googleapis.com: server misbehaving."; res.Bump != nil || res.Note != want {
		t.Errorf("result %+v, want no loop and the note %q", res, want)
	}
	if cards := slices.DeleteFunc(bumpCards(t, b), func(c kernel.Task) bool { return c.Source != kernel.SourceBump }); len(cards) != 0 {
		t.Errorf("cards %+v, want none", cards)
	}
}

// An update whose list names held lines behind files one human card that
// names them, then none until 60 days after that card's filing; an update
// with none behind files none.
func TestTheUpdateFilesTheHeldCardAtMostEvery60Days(t *testing.T) {
	b := newBumpRig(t, bumpUpdated{})
	if _, err := b.run(); err != nil {
		t.Fatal(err)
	}
	if cards := bumpHeldCards(t, b); len(cards) != 0 {
		t.Fatalf("nothing behind: %d human cards, want none", len(cards))
	}

	for _, c := range []struct {
		age  int
		want int
	}{{59, 1}, {61, 2}} {
		t.Run(fmt.Sprintf("%d days", c.age), func(t *testing.T) {
			b := newBumpRig(t, bumpUpdated{held: bumpHeld})
			if _, err := b.run(); err != nil {
				t.Fatal(err)
			}
			cards := bumpHeldCards(t, b)
			if len(cards) != 1 {
				t.Fatalf("%d human cards after the first run, want one", len(cards))
			}
			card := cards[0]
			for _, want := range []string{"Start the update round for 3 lines the update holds",
				"- factory.talos.dev/installer held at v1.14.1, newest v1.14.8\n- tofu held at v1.12.6, newest v1.13.11\n- docker.io/temporalio/server held at 1.32.3, newest 1.34.0\n",
				"Start the update round with a local agent on the machine that runs the factory (skill `update-round`)"} {
				if !strings.Contains(card.Objective, want) {
					t.Errorf("card %s's objective %q lacks %q", card.ID, card.Objective, want)
				}
			}
			if card.Source != kernel.SourceRoutine || kernel.Final(card.Status) {
				t.Errorf("card %s: source %s, status %s; want a routine's card that waits", card.ID, card.Source, card.Status)
			}
			if _, err := b.store.DB().ExecContext(t.Context(), `UPDATE tasks SET status = 'done', finished_at = now(), created_at = now() - make_interval(days => $2) WHERE id = $1`,
				card.ID, c.age); err != nil {
				t.Fatal(err)
			}
			if _, err := b.runAt(bumpDue.Add(7 * 24 * time.Hour)); err != nil {
				t.Fatal(err)
			}
			if got := len(bumpHeldCards(t, b)); got != c.want {
				t.Errorf("a done card %d days old: %d human cards, want %d", c.age, got, c.want)
			}
		})
	}
}
