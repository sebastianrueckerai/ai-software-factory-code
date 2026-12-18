package upkeep_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/codehealth"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

func functions(path string, v float64) codehealth.Number {
	return codehealth.Number{Metric: "long_functions", Path: path, Value: v, Unit: "functions", Better: "lower"}
}

// measureAt stores the numbers of a commit measured d days before bumpDue.
func (r *reviewRig) measureAt(commit string, d float64, rows ...codehealth.Number) {
	r.t.Helper()
	at := bumpDue.Add(-time.Duration(d * float64(24*time.Hour)))
	if err := r.runner.Health.AddNumbers(r.t.Context(), bumpRepo, commit, at, rows); err != nil {
		r.t.Fatal(err)
	}
}

// steady is eleven weekly measurements, 70 days back to now, of long_functions:
// the project 10 and the directory pkg 2, the newest one (w0, at bumpDue) with
// the project at now and pkg at nowPkg and, in pkg, 3 candidates for unused code.
func (r *reviewRig) steady(now, nowPkg float64) {
	r.t.Helper()
	for k := 1; k <= 10; k++ {
		r.measureAt(fmt.Sprintf("w%d", k), float64(7*k), functions(".", 10), functions("pkg", 2))
	}
	r.measureAt("w0", 0, functions(".", now), functions("pkg", nowPkg),
		codehealth.Number{Metric: codehealth.UnusedMetric, Path: "pkg", Value: 3, Unit: "declarations", Better: "lower"})
}

// pkgCard is a card of three days ago that changed pkg/x.go by 10 lines and
// was reverted two days ago: pkg has one alert or revert in the last 28 days.
func (r *reviewRig) pkgCard() {
	r.t.Helper()
	ctx := r.t.Context()
	if _, err := r.runner.Health.AddChanges(ctx, bumpRepo, []codehealth.Change{{Commit: "cc1", CommittedAt: bumpDue.Add(-72 * time.Hour), Path: "pkg/x.go", Added: 10}}); err != nil {
		r.t.Fatal(err)
	}
	_, err := r.store.DB().ExecContext(ctx, `INSERT INTO tasks (id, repository, kind, source, status, track, objective, budget_eur, created_at, finished_at, merge_commit, reverted_at)
		VALUES ('k1', $1, 'agent', 'webhook', 'done', 'direct', 'work', 1, $2, $2, 'cc1', $3)`, bumpRepo, bumpDue.Add(-72*time.Hour), bumpDue.Add(-48*time.Hour))
	if err != nil {
		r.t.Fatal(err)
	}
}

// reviewCards are the cards of the review routine: the cards of the project but the seeded k1.
func (r *reviewRig) reviewCards() []kernel.Task {
	r.t.Helper()
	var out []kernel.Task
	for _, c := range bumpCards(r.t, r.bumpRig) {
		if c.ID != "k1" {
			out = append(out, c)
		}
	}
	return out
}

func (r *reviewRig) reviews() int {
	r.t.Helper()
	var n int
	if err := r.store.DB().QueryRowContext(r.t.Context(), `SELECT count(*) FROM code_reviews WHERE repository = $1`, bumpRepo).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func (r *reviewRig) closeCard(c kernel.Task) {
	r.t.Helper()
	if err := r.store.TransitionTask(r.t.Context(), c.ID, cases.HumanCardWaits, "done"); err != nil {
		r.t.Fatal(err)
	}
}

const reviewBodyOne = `long_functions: 10 -> 14 functions (usual monthly change 0)

Where:
long_functions: pkg

What these places cost:
pkg: alerts and reverts 1, median cost: fewer than 3 cards, failed checks 0, hotspots pkg/x.go

Candidates for unused code:
pkg: 3

Scope for a cleanup: the places listed under "Where".`

// Eleven weekly measurements, w10 (70 days back) to w1, hold 10, and w0 at
// bumpDue 14. Run 1 is at bumpDue + 1h. Its value is w0's 14; its base is
// the newest measurement at or before 30 days back: w5, 35 days, 10. Its
// usual change reads the points Due - 7k days for k = 0..5, the last whose
// month back (7k + 30 <= 70) still holds a measurement: sizes 4 (k = 0)
// and 0 (k = 1..5), median 0 over 6 sizes. 4 > 2 x 0: worse. Where: pkg,
// 6 against 2 at w5. The replay finds nothing (the same 10 at every point).
// Run 2 finds the card open and holds. After the card is done, run 3 has
// the stored bases: long_functions 14 against 14, and the three project
// values (the card makes them known now: 100, 0 and 0) against themselves,
// each with a single size, so 4 examined and 3 with too little history:
// nothing worse, no second card. w-1 (30, pkg
// 20) after that: 30 against the stored 14 is worse, and the places are read
// from the first review's time: pkg 20 against w0's 6.
func TestCodeReviewFilesOneCardWhileItsCardIsOpenAndAgainWhenTheNumbersWorsenAgain(t *testing.T) {
	r := newReviewRig(t, nil, "")
	r.steady(14, 6)
	r.pkgCard()
	outcome, note, err := r.review()
	cards := r.reviewCards()
	if err != nil || outcome != "filed" || len(cards) != 1 {
		t.Fatalf("run 1: %q %q %v, %d cards", outcome, note, err, len(cards))
	}
	card := cards[0]
	if card.Kind != "human" || card.Source != kernel.SourceRoutine {
		t.Errorf("card %+v, want a routine's human card", card)
	}
	wantNote := fmt.Sprintf("numbers: no change; findings: the check script has no mode deep; comparison: 1 number clearly worse, review card %s filed; in the stored past this rule would have filed 0 cards", cases.ShownName(card))
	if note != wantNote {
		t.Errorf("note %q, want %q", note, wantNote)
	}
	if !strings.HasPrefix(card.Objective, "Code review: 1 number got worse\n\n") || !strings.Contains(card.Objective, "Info: "+reviewBodyOne+"\n\n"+"filed by the factory · routine review · run 1") {
		t.Errorf("card text:\n%s", card.Objective)
	}
	if r.reviews() != 1 {
		t.Errorf("%d reviews stored, want 1", r.reviews())
	}

	outcome, note, err = r.review()
	if want := fmt.Sprintf("numbers: no change; findings: the check script has no mode deep; comparison: held, the review card %s is open", cases.ShownName(card)); err != nil || outcome != "no change" || note != want {
		t.Fatalf("run 2: %q %q %v, want %q", outcome, note, err, want)
	}
	if len(r.reviewCards()) != 1 || r.reviews() != 1 {
		t.Errorf("a held run left %d cards and %d reviews", len(r.reviewCards()), r.reviews())
	}

	r.closeCard(card)
	outcome, note, err = r.review()
	if want := "numbers: no change; findings: the check script has no mode deep; comparison: no number is clearly worse (4 examined, 3 with too little history)"; err != nil || outcome != "no change" || note != want {
		t.Fatalf("run 3: %q %q %v, want %q", outcome, note, err, want)
	}
	if len(r.reviewCards()) != 1 || r.reviews() != 1 {
		t.Errorf("the same values filed again: %d cards, %d reviews", len(r.reviewCards()), r.reviews())
	}

	r.measureAt("w-1", -3.5/24, functions(".", 30), functions("pkg", 20))
	outcome, note, err = r.review()
	cards = r.reviewCards()
	if err != nil || outcome != "filed" || len(cards) != 2 || r.reviews() != 2 {
		t.Fatalf("run 4: %q %q %v, %d cards, %d reviews", outcome, note, err, len(cards), r.reviews())
	}
	second := cards[1]
	if second.ID == card.ID {
		second = cards[0]
	}
	if want := "Info: long_functions: 14 -> 30 functions (usual monthly change 0)\n\nWhere:\nlong_functions: pkg\n"; !strings.Contains(second.Objective, want) {
		t.Errorf("second card text:\n%s\nwant it to hold %q", second.Objective, want)
	}
	if strings.Contains(note, "in the stored past") {
		t.Errorf("note %q holds the replay, which only a repository with no review gets", note)
	}
}

// All values 10: base 10, change 0, sizes 6. Nothing is filed and no review
// row is written. The replay line is on the first run.
func TestCodeReviewWithNothingWorseFilesNothing(t *testing.T) {
	r := newReviewRig(t, nil, "")
	r.steady(10, 2)
	outcome, note, err := r.review()
	want := "numbers: no change; findings: the check script has no mode deep; comparison: no number is clearly worse (1 examined, 0 with too little history); in the stored past this rule would have filed 0 cards"
	if err != nil || outcome != "no change" || note != want {
		t.Fatalf("%q %q %v, want %q", outcome, note, err, want)
	}
	if len(r.reviewCards()) != 0 || r.reviews() != 0 {
		t.Errorf("%d cards, %d reviews, want none", len(r.reviewCards()), r.reviews())
	}
}

// w3 (35 days back) holds 1, w0 100. The base at 30 days back is w3's 1. The
// points Due - 7k days: k = 0 has a value now and one a month back (w3), k = 1
// has a value but none 37 days back: one size, too little history.
func TestCodeReviewWithTooLittleHistoryFilesNothing(t *testing.T) {
	r := newReviewRig(t, nil, "")
	r.measureAt("w3", 35, functions(".", 1))
	r.measureAt("w0", 0, functions(".", 100))
	outcome, note, err := r.review()
	want := "numbers: no change; findings: the check script has no mode deep; comparison: no number is clearly worse (1 examined, 1 with too little history); in the stored past this rule would have filed 0 cards"
	if err != nil || outcome != "no change" || note != want {
		t.Fatalf("%q %q %v, want %q", outcome, note, err, want)
	}
	if len(r.reviewCards()) != 0 || r.reviews() != 0 {
		t.Errorf("%d cards, %d reviews, want none", len(r.reviewCards()), r.reviews())
	}
}

// A repository with no measured number and no card examines nothing.
func TestCodeReviewWithNoNumbersSaysNoChange(t *testing.T) {
	r := newReviewRig(t, []string{"comparison"})
	outcome, note, err := r.review()
	if err != nil || outcome != "no change" || note != "comparison: no change" {
		t.Fatalf("%q %q %v", outcome, note, err)
	}
}

// With cleanup start the same text is filed as an agent card, whose workflow starts, and the review is stored with it.
func TestCodeReviewWithCleanupStartFilesAnAgentCard(t *testing.T) {
	r := newReviewRigWith(t, func(rt *policy.Routine) { rt.Cleanup = policy.CleanupStart }, "")
	r.steady(14, 6)
	r.pkgCard()
	outcome, note, err := r.review()
	cards := r.reviewCards()
	if err != nil || outcome != "filed" || len(cards) != 1 {
		t.Fatalf("%q %q %v, %d cards", outcome, note, err, len(cards))
	}
	card := cards[0]
	if card.Kind == "human" || !strings.HasPrefix(card.Objective, "Code review: 1 number got worse\n\n"+reviewBodyOne) {
		t.Errorf("card %q:\n%s", card.Kind, card.Objective)
	}
	if want := fmt.Sprintf("comparison: 1 number clearly worse, cleanup card %s filed", cases.ShownName(card)); !strings.Contains(note, want) {
		t.Errorf("note %q lacks %q", note, want)
	}
	if got := r.wf.started; len(got) != 1 || got[0] != card.ID {
		t.Errorf("workflows started %v, want %s", got, card.ID)
	}
	review, ok, err := r.runner.Health.LastReview(t.Context(), bumpRepo)
	if err != nil || !ok || review.TaskID != card.ID {
		t.Errorf("review %+v, %v, %v, want the card %s", review, ok, err, card.ID)
	}
}
