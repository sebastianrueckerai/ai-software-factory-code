package freeze_test

import (
	"slices"

	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// closeComments are the bodies of the comments on the cap card's issue.
func (r *monthRig) closeComments(c kernel.Task) []string {
	return comments(r.f, capRepo, c.IssueNumber)
}

// A cap of 544 reached at 544 files one card and one alert. A raise to 600 with 544 spent files
// nothing new, even where a refusal the old version made stands, and closes the card with the
// raise's comment. At 600 spent a second card and alert come.
func TestARaiseClosesTheCapCardAndTheNewCapFilesItsOwn(t *testing.T) {
	r := newMonthRig(t, 544)
	m := r.month
	r.spend(544, time.Now())
	r.mustCheck()
	want := []string{m + "/50", m + "/80", m + "/100/544"}
	r.wantAlerts(want...)
	first := r.card(m + "/100/544")
	activated := time.Now().Add(-time.Minute)
	r.version(5, 600, activated)
	r.refuse(capRefusal, activated.Add(-5*time.Minute).UTC().Truncate(time.Second))
	r.mustCheck()
	r.wantAlerts(want...)
	if got := task(t, r.s, first.ID); got.Status != "done" || r.issueCount() != 1 {
		t.Fatalf("first card = %s, issues %d, want done and 1", got.Status, r.issueCount())
	}
	if got := r.closeComments(first); !slices.Equal(got, []string{"The month cap is 600.00 EUR in policy version 5, so the cap card closes."}) {
		t.Fatalf("close comments = %q", got)
	}
	r.spend(56, time.Now())
	r.mustCheck()
	r.wantAlerts(append(want, m+"/100/600")...)
	if got := r.card(m + "/100/600"); got.Status != "waiting-human" || got.ID == first.ID || r.issueCount() != 2 {
		t.Fatalf("second card = %+v, issues %d", got, r.issueCount())
	}
}
