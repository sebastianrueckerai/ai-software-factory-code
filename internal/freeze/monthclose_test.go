package freeze_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// lastMonth rewrites the alert of card fp to name the month before this one, as the earlier
// month's alarm would have left it.
func (r *monthRig) lastMonth(fp string) string {
	r.t.Helper()
	prev := r.start.AddDate(0, -1, 0).Format("2006-01")
	exec(r.t, r.s, `UPDATE alerts SET detail = jsonb_set(detail, '{month}', to_jsonb($2::text)) WHERE kind = $1 AND fingerprint = $3`, factoryd.AlertMonthCap, prev, fp)
	return prev
}

// closeComments are the bodies of the comments on the cap card's issue.
func (r *monthRig) closeComments(c kernel.Task) []string {
	return comments(r.f, capRepo, c.IssueNumber)
}

// withdrawn is the one question_withdrawn row of card id, with its reason and moments, and the
// case it names, which the row's reason withdrew.
func (r *monthRig) withdrawn(id, reason string, said kernel.Moments) {
	r.t.Helper()
	rows := events(r.t, r.s, id, kernel.EventQuestionWithdrawn)
	if len(rows) != 1 {
		r.t.Fatalf("card %s has %d question_withdrawn rows, want 1: %+v", id, len(rows), rows)
	}
	row := rows[0]
	if row.Actor != kernel.FactoryDecider || row.Via != kernel.ViaFactoryd || row.Detail["reason"] != reason {
		r.t.Fatalf("withdrawn row = %+v, want the factory's with reason %q", row, reason)
	}
	got := factoryd.MomentsOf(row.Detail)
	if len(got) != len(said) {
		r.t.Fatalf("row moments = %+v, want %+v", got, said)
	}
	for i := range said {
		if !got[i].At.Equal(said[i].At) || got[i].Layout != said[i].Layout {
			r.t.Fatalf("row moments = %+v, want %+v", got, said)
		}
	}
	caseID, _ := row.Detail["case_id"].(float64)
	c, err := r.s.CaseByID(context.Background(), int64(caseID))
	if err != nil || c.TaskID != id || c.Status != factoryd.CaseWithdrawn || c.Resolution == nil || c.Resolution.Reason != reason {
		r.t.Fatalf("the row's case = %+v (%v), want card %s's, withdrawn with %q", c, err, id, reason)
	}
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

// A reset of the month's count closes the cap card, as a raise does, and files no alert. When
// 544 are counted since the reset (1088.00 in all) the count's own alerts and a second card
// come, naming the reset, and a further check files nothing.
func TestAResetClosesTheCapCardAndTheCountSinceItFilesItsOwn(t *testing.T) {
	r := newMonthRig(t, 544)
	m := r.month
	r.spend(544, r.start)
	r.mustCheck()
	first := r.card(m + "/100/544")
	pressed := time.Now().UTC().Truncate(time.Minute)
	r.reset("sebastian", pressed)
	r.spend(0.4, time.Now())
	r.mustCheck()
	want := []string{m + "/50", m + "/80", m + "/100/544"}
	r.wantAlerts(want...)
	if got := task(t, r.s, first.ID); got.Status != "done" || r.issueCount() != 1 {
		t.Fatalf("first card = %s, issues %d, want done and 1", got.Status, r.issueCount())
	}
	hhmm := pressed.Format("15:04")
	if got, w := r.closeComments(first), []string{"sebastian reset the month's count at " + hhmm + " UTC, so the cap card closes."}; !slices.Equal(got, w) {
		t.Fatalf("close comments = %q, want %q", got, w)
	}
	r.spend(543.6, time.Now())
	r.mustCheck()
	r.wantAlerts(append(want, m+"/50/reset-1", m+"/80/reset-1", m+"/100/544/reset-1")...)
	second := r.card(m + "/100/544/reset-1")
	if second.Status != "waiting-human" || second.ID == first.ID || r.issueCount() != 2 {
		t.Fatalf("second card = %+v, issues %d", second, r.issueCount())
	}
	body := r.issueText(2)
	for _, w := range []string{
		"is 1088.00 EUR; counted since ",
		", when sebastian reset the month's count: 544.00 EUR of the cap of 544.00 EUR (`budget.month_eur`).",
	} {
		if !strings.Contains(body, w) {
			t.Errorf("the second card lacks %q:\n%s", w, body)
		}
	}
	r.mustCheck()
	if got := task(t, r.s, second.ID); got.Status != "waiting-human" || r.issueCount() != 2 {
		t.Fatalf("the next check: second card %s, %d issues, want it open and no third", got.Status, r.issueCount())
	}
}

// A card of an earlier month still open closes with the month's comment, whatever the cap in
// force, even a cap of 0, which raises nothing else.
func TestAnEndedMonthsCardClosesWhateverTheCap(t *testing.T) {
	for _, limit := range []float64{50, 0} {
		r := newMonthRig(t, 50)
		r.spend(50, time.Now())
		r.mustCheck()
		card := r.card(r.month + "/100/50")
		prev := r.lastMonth(r.month + "/100/50")
		r.version(6, limit, time.Now().Add(-time.Hour))
		r.mustCheck()
		if got := task(t, r.s, card.ID); got.Status != "done" {
			t.Fatalf("cap %v: the earlier month's card = %s, want done", limit, got.Status)
		}
		if got := r.closeComments(card); !slices.Equal(got, []string{"The UTC month " + prev + " ended, so the cap card closes."}) {
			t.Fatalf("cap %v: close comments = %q", limit, got)
		}
	}
}

// When one of two open cards fails to close, the other still closes, the 600 card and alert are
// filed, and Check returns the error each time one close fails.
func TestACardThatFailsToCloseStopsNoOtherCardNorTheFilingOfTheNew(t *testing.T) {
	r := newMonthRig(t, 50)
	r.spend(50, r.start)
	r.mustCheck()
	prev := r.card(r.month + "/100/50")
	r.lastMonth(r.month + "/100/50")
	r.version(4, 544, time.Now().Add(-time.Hour))
	r.spend(494, r.start)
	r.fault.set(500, on("PATCH", "/issues/1"))
	if err := r.check(); err == nil {
		t.Fatal("a failed close returned no error")
	}
	cur := r.card(r.month + "/100/544")
	if got := task(t, r.s, prev.ID).Status; got != "waiting-human" || cur.Status != "waiting-human" {
		t.Fatalf("after the failed close: earlier %s, this month's %s, want both waiting", got, cur.Status)
	}
	r.version(5, 600, time.Now().Add(-time.Minute))
	r.spend(61, time.Now())
	r.fault.set(500, on("PATCH", "/issues/1"))
	if err := r.check(); err == nil {
		t.Fatal("a failed close returned no error")
	}
	done := 0
	for _, id := range []string{prev.ID, cur.ID} {
		if task(t, r.s, id).Status == "done" {
			done++
		}
	}
	if done != 1 {
		t.Fatalf("%d of the two old cards closed, want 1", done)
	}
	if got := r.card(r.month + "/100/600"); got.Status != "waiting-human" {
		t.Fatalf("the 600 card = %+v", got)
	}
}
