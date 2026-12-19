package upkeep_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/activityio"
)

// sarifOf is a document of the results rule i, file fi.go, line i, for each i in from..to.
func sarifOf(from, to int) string {
	var results []string
	for i := from; i <= to; i++ {
		results = append(results, fmt.Sprintf(`{"ruleId":"r%d","message":{"text":"message %d"},"locations":[{"physicalLocation":{"artifactLocation":{"uri":"f%d.go"},"region":{"startLine":%d}}}]}`, i, i, i, i))
	}
	return `{"version":"2.1.0","runs":[{"results":[` + strings.Join(results, ",") + `]}]}`
}

func (r *reviewRig) findings() (rows int, tasks int) {
	r.t.Helper()
	if err := r.store.DB().QueryRowContext(r.t.Context(), `SELECT count(*), count(DISTINCT task_id) FROM code_findings WHERE repository = $1`, bumpRepo).Scan(&rows, &tasks); err != nil {
		r.t.Fatal(err)
	}
	return rows, tasks
}

func (r *reviewRig) lastSeen() string {
	r.t.Helper()
	var s string
	if err := r.store.DB().QueryRowContext(r.t.Context(), `SELECT string_agg(DISTINCT to_char(last_seen AT TIME ZONE 'UTC', 'HH24:MI'), ',') FROM code_findings WHERE repository = $1`, bumpRepo).Scan(&s); err != nil {
		r.t.Fatal(err)
	}
	return s
}

func clean(files map[string]string) map[string]string {
	files["deep.err"], files["deep.exit"] = "", "0"
	return files
}

// Two new findings file two agent cards, titled and written from the result;
// the same document again files none and moves last_seen to the run's time
// (bumpDue is 09:00, run n is n hours later); the run does not hold the next:
// a third document with one more finding files that one.
func TestCodeReviewFilesOneAgentCardPerNewFindingAndNoneForAKnownOne(t *testing.T) {
	r := newReviewRig(t, []string{"findings"}, "")
	r.deep = clean(map[string]string{"findings.sarif": sarifOf(1, 2)})
	outcome, note, err := r.review()
	if err != nil || outcome != "reported" || note != "findings: 2 new, 2 cards filed, 0 known" {
		t.Fatalf("run 1: %q %q %v", outcome, note, err)
	}
	cards := r.reviewCards()
	if len(cards) != 2 {
		t.Fatalf("%d cards, want 2", len(cards))
	}
	for _, c := range cards {
		if c.Kind != "agent" {
			t.Errorf("card %s is a %s card, want agent", c.ID, c.Kind)
		}
	}
	want := "Finding: r1 in f1.go\n\nmessage 1\n\nLocation: f1.go:1\n\nFound by the code review of 2026-03-11."
	if !strings.Contains(cards[0].Objective, want) && !strings.Contains(cards[1].Objective, want) {
		t.Errorf("no card holds %q:\n%s\n%s", want, cards[0].Objective, cards[1].Objective)
	}
	if rows, tasks := r.findings(); rows != 2 || tasks != 2 || r.lastSeen() != "10:00" {
		t.Errorf("%d findings of %d cards, last seen %s, want 2, 2, 10:00", rows, tasks, r.lastSeen())
	}

	outcome, note, err = r.review()
	if err != nil || outcome != "no change" || note != "findings: 0 new, 0 cards filed, 2 known" {
		t.Fatalf("run 2: %q %q %v", outcome, note, err)
	}
	if len(r.reviewCards()) != 2 || r.lastSeen() != "11:00" {
		t.Errorf("%d cards, last seen %s, want 2 and 11:00", len(r.reviewCards()), r.lastSeen())
	}

	r.deep["findings.sarif"] = sarifOf(1, 3)
	if _, note, err = r.review(); err != nil || note != "findings: 1 new, 1 card filed, 2 known" || len(r.reviewCards()) != 3 {
		t.Fatalf("run 3: %q %v, %d cards", note, err, len(r.reviewCards()))
	}
}

// Seven new findings file five and store five; the next run files the other two.
func TestCodeReviewFilesAtMostFiveFindingsAndTheNextRunTheRest(t *testing.T) {
	r := newReviewRig(t, []string{"findings"}, "")
	r.deep = clean(map[string]string{"findings.sarif": sarifOf(1, 7)})
	if _, note, err := r.review(); err != nil || note != "findings: 7 new, 5 cards filed, 0 known" {
		t.Fatalf("run 1: %q %v", note, err)
	}
	if rows, tasks := r.findings(); rows != 5 || tasks != 5 || len(r.reviewCards()) != 5 {
		t.Errorf("%d findings, %d cards: want 5 and 5", rows, len(r.reviewCards()))
	}
	if _, note, err := r.review(); err != nil || note != "findings: 2 new, 2 cards filed, 5 known" {
		t.Fatalf("run 2: %q %v", note, err)
	}
	if rows, _ := r.findings(); rows != 7 || len(r.reviewCards()) != 7 {
		t.Errorf("%d findings, %d cards: want 7 and 7", rows, len(r.reviewCards()))
	}
}

func TestCodeReviewFindingsWithoutAnyResultSaysSo(t *testing.T) {
	r := newReviewRig(t, []string{"findings"}, "")
	r.deep = clean(map[string]string{"findings.sarif": `{"runs":[{"results":[]}]}`})
	outcome, note, err := r.review()
	if err != nil || outcome != "no change" || note != "findings: none" {
		t.Fatalf("%q %q %v", outcome, note, err)
	}
}

// A script that fails or runs past its time, with no document, and a
// document the parser refuses fail the stage for good with the project, the
// cause and the last five lines; a script that failed after it printed
// findings still files them, and the line names its exit.
func TestCodeReviewFindingsFailOnABadScript(t *testing.T) {
	log := "one\ntwo\nthree\nfour\nfive\nsix\n"
	for _, c := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"failed", map[string]string{"findings.sarif": "", "deep.err": log, "deep.exit": "2"}, []string{"bash check deep exited with 2", "two\nthree\nfour\nfive\nsix"}},
		{"timeout", map[string]string{"findings.sarif": sarifOf(1, 1), "deep.err": log, "deep.exit": "124"}, []string{"ran past its 900 seconds", "two\nthree\nfour\nfive\nsix"}},
		{"malformed", map[string]string{"findings.sarif": `{"runs":[{"results":[{"message":{}}]}]}`, "deep.err": log, "deep.exit": "0"}, []string{"result 0: no ruleId", "two\nthree\nfour\nfive\nsix"}},
		{"empty", map[string]string{"findings.sarif": "", "deep.err": log, "deep.exit": "0"}, []string{"sarif:", "two\nthree\nfour\nfive\nsix"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newReviewRig(t, []string{"findings"}, "")
			r.deep = c.files
			_, _, err := r.review()
			if err == nil || !activityio.IsTerminal(err) || !strings.Contains(err.Error(), "project "+bumpProject) || strings.Contains(err.Error(), "one") {
				t.Fatalf("error %v, want a terminal one that names the project and not the first line", err)
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %v lacks %q", err, w)
				}
			}
			if rows, _ := r.findings(); rows != 0 || len(r.reviewCards()) != 0 {
				t.Errorf("%d findings and %d cards, want none", rows, len(r.reviewCards()))
			}
		})
	}
	r := newReviewRig(t, []string{"findings"}, "")
	r.deep = map[string]string{"findings.sarif": sarifOf(1, 1), "deep.err": log, "deep.exit": "1"}
	if _, note, err := r.review(); err != nil || note != "findings: 1 new, 1 card filed, 0 known, bash check deep exited with 1" {
		t.Fatalf("a failed script with a document: %q %v", note, err)
	}
}

// A finding that a complete document no longer holds is corrected: its row
// goes, and the same finding later is new and files a card. Run 1 files r1
// and r2. Run 2's document holds r2 alone: r1 is corrected. Run 3 holds r1
// and r2 again: r1 is new and files its second card. Run 4 holds r2 alone
// but the script failed: nothing is corrected. Run 5 holds r3 to r1002,
// 1,000 results, the cap, so the document may have left results out:
// nothing is corrected, and five of the new ones are filed. Run 6's empty
// document corrects the seven rows.
func TestCodeReviewCorrectsAFindingThatACompleteDocumentNoLongerHolds(t *testing.T) {
	r := newReviewRig(t, []string{"findings"}, "")
	step := func(run int, sarif, exit, wantNote string, wantRows, wantCards int) {
		t.Helper()
		r.deep = map[string]string{"findings.sarif": sarif, "deep.err": "", "deep.exit": exit}
		_, note, err := r.review()
		if err != nil || note != wantNote {
			t.Fatalf("run %d: %q %v, want %q", run, note, err, wantNote)
		}
		if rows, _ := r.findings(); rows != wantRows || len(r.reviewCards()) != wantCards {
			t.Errorf("run %d: %d findings and %d cards, want %d and %d", run, rows, len(r.reviewCards()), wantRows, wantCards)
		}
	}
	step(1, sarifOf(1, 2), "0", "findings: 2 new, 2 cards filed, 0 known", 2, 2)
	step(2, sarifOf(2, 2), "0", "findings: 0 new, 0 cards filed, 1 known, 1 corrected", 1, 2)
	step(3, sarifOf(1, 2), "0", "findings: 1 new, 1 card filed, 1 known", 2, 3)
	step(4, sarifOf(2, 2), "1", "findings: 0 new, 0 cards filed, 1 known, bash check deep exited with 1", 2, 3)
	step(5, sarifOf(3, 1002), "0", "findings: 1000 new, 5 cards filed, 0 known", 7, 8)
	step(6, `{"runs":[{"results":[]}]}`, "0", "findings: none, 7 corrected", 0, 8)
}
