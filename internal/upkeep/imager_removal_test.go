package upkeep_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

const imagerDay = 24 * time.Hour

// imagerBothRows saves the rows of demo-app's default and browser images,
// pinned since daysDefault and daysBrowser days before the test starts.
func imagerBothRows(r *imagerRig, daysDefault, daysBrowser int) {
	r.SavePin(factoryd.ImagePinRow{Project: "demo-app", Image: "default", Key: imagerKeyDefault, Digest: imagerSHA('d'),
		Since: r.Start.Add(-time.Duration(daysDefault) * imagerDay), Retained: true})
	r.SavePin(factoryd.ImagePinRow{Project: "demo-app", Image: "browser", Key: imagerKeyBrowser, Digest: imagerSHA('b'),
		Since: r.Start.Add(-time.Duration(daysBrowser) * imagerDay), Retained: true})
}

// imagerChecked is when the imager last checked demo-app's browser image,
// as its row keeps it; zero for never.
func imagerChecked(r *imagerRig) time.Time {
	row, _ := r.Pin("demo-app", "browser")
	return row.CheckedAt
}

// An image but default, pinned for 30 days, that no card named or ran on
// since then, is asked about once a day: a failed check is tried the next
// day; once unused, one removal card is filed, and none while it is open or
// within 30 days of its end, then again, and none after a merge.
func TestImagerFilesOneRemovalCardForAnUnusedImage(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerBothImages, Edit: imagerBothPinned}, func(r *imagerRig) {
		t := r.T
		imagerBothRows(r, 60, 29)
		pass := func(d time.Duration) {
			imagerAt(r, d)
			r.Pass()
		}
		pass(0)
		if got := imagerChecked(r); !got.IsZero() {
			t.Fatalf("a 29 days old pin was checked at %v", got)
		}
		r.BreakUsed()
		pass(25 * time.Hour)
		r.FixUsed()
		if got := imagerChecked(r); !got.Equal(r.Start.Add(25 * time.Hour)) {
			t.Fatalf("the failed check was kept as checked at %v, want 25h", got)
		}
		pass(26 * time.Hour)
		if got := imagerChecked(r); !got.Equal(r.Start.Add(25 * time.Hour)) {
			t.Fatalf("a check within the day of the failed one ran: checked at %v", got)
		}
		r.Edit(map[string]string{"factory/routines/note.md": "a person's edit\n"})
		r.Task(kernel.Task{ID: "t-ran", Status: "running", Repository: imagerDemoRepo, Image: "browser"})
		pass(50 * time.Hour)
		if got := r.Issues(); len(got) != 0 {
			t.Fatalf("issues %+v; want none while a card names the image", got)
		}
		if got := imagerChecked(r); !got.Equal(r.Start.Add(50 * time.Hour)) {
			t.Fatalf("checked at %v, want 50h: the day after the failed check", got)
		}

		r.Finish("t-ran", "done", r.Start.Add(-45*imagerDay))
		if _, err := r.DB.ExecContext(r.Ctx, `UPDATE tasks SET image = '', created_at = $2 WHERE id = $1`, "t-ran", r.Start.Add(-45*imagerDay)); err != nil {
			t.Fatal(err)
		}
		pass(75 * time.Hour)
		title := "Remove the unused image browser"
		head := "Why: No card ran on the image browser for 30 days, and its builds and pin cost space.\n\nSummary: It deletes the image's entry from the project's images file " +
			"and changes nothing else. The factory's check runs on the change, and after the merge the factory unpins the image.\n\n---\n\n"
		body := "Image browser of project demo-app has been pinned for 30 days, and no card ran on it in that time.\n\n" +
			"Delete the browser entry from factory/images.yaml and change nothing else; where it is the file's only entry, delete the file, as an images file declares one image at least. " +
			"After this card merges, the factory unpins the image, keeps its last build in the store for 30 days, then deletes it.\n\n" +
			"Acceptance:\n- factory/images.yaml no longer declares image browser.\n- factory/images.yaml passes the factory's check, which the policy gate runs on this pull request.\n\n" +
			"```card\nrung: cheap\nrung_reason: one entry deleted\n```"
		issues := r.Issues()
		if len(issues) != 1 || issues[0].Title != title || strings.TrimPrefix(issues[0].Body, "") != head+body {
			t.Fatalf("issues %+v; want one titled %q with the head and body", issues, title)
		}
		row, _ := r.Pin("demo-app", "browser")
		card, ok := r.Card(row.RemovalTask)
		if !ok || card.Source != factoryd.SourceImageRemoval || card.Repository != imagerDemoRepo || card.IssueNumber != issues[0].Number || card.Status != "queued" ||
			card.Objective != title+"\n\n"+body || card.Parent != "" || card.Rung != factoryd.RungCheap || card.BudgetEUR <= 0 {
			t.Fatalf("the card %+v", card)
		}
		if !slices.Equal(r.Signals.Started, []string{card.ID}) {
			t.Fatalf("workflows started %q, want the card's", r.Signals.Started)
		}

		pass(76 * time.Hour)
		pass(100 * time.Hour)
		r.Finish(card.ID, "closed", r.Start.Add(100*time.Hour))
		pass(125 * time.Hour)
		if got := r.Issues(); len(got) != 1 {
			t.Fatalf("with the card open, then declined a day ago: issues %d", len(got))
		}
		pass(100*time.Hour + 30*imagerDay)
		row, _ = r.Pin("demo-app", "browser")
		if got := r.Issues(); len(got) != 2 || row.RemovalTask == card.ID || row.RemovalTask == "" {
			t.Fatalf("30 days after the decline: issues %d, row %+v", len(got), row)
		}
		r.Finish(row.RemovalTask, "merged", r.Start.Add(100*time.Hour+30*imagerDay))
		pass(125*time.Hour + 30*imagerDay)
		if got := r.Issues(); len(got) != 2 {
			t.Fatalf("with the second card merged: issues %d, want 2", len(got))
		}
	})
}

// The removal card's id is on the image's row before the card is filed: a
// filing that failed files at the next day's check under that id, once.
func TestImagerFilesTheRemovalCardUnderItsRowsID(t *testing.T) {
	imagerTest(t, imagerOpts{Images: imagerBothImages, Edit: imagerBothPinned}, func(r *imagerRig) {
		t := r.T
		r.SavePin(factoryd.ImagePinRow{Project: "demo-app", Image: "browser", Key: imagerKeyBrowser, Digest: imagerSHA('b'),
			Since: r.Start.Add(-31 * imagerDay), Retained: true})
		r.Forge.FailTimes("POST /api/v1/repos/demo-app/demo-app/issues", 1, 500, `{"message":"boom"}`)
		r.Pass()
		row, _ := r.Pin("demo-app", "browser")
		id := row.RemovalTask
		if _, ok := r.Card(id); id == "" || ok || len(r.Issues()) != 0 {
			t.Fatalf("row %+v; want the card's id on the row, no card, no issue", row)
		}
		imagerAt(r, imagerDay-time.Minute)
		r.Pass()
		if len(r.Issues()) != 0 {
			t.Fatalf("the check ran again within the day")
		}
		imagerAt(r, imagerDay)
		r.Pass()
		row, _ = r.Pin("demo-app", "browser")
		card, ok := r.Card(id)
		if !ok || card.Source != factoryd.SourceImageRemoval || len(r.Issues()) != 1 || row.RemovalTask != id {
			t.Fatalf("card %+v, issues %d, row %+v; want the one card under %s", card, len(r.Issues()), row, id)
		}
	})
}
