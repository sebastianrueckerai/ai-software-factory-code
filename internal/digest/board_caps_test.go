package digest_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A cap whose count a human reset names the press after its figures: its time in UTC, dated when
// pressed on an earlier day than the digest's, who, and the count it ended. A month without one names none.
func TestTheBoardDigestNamesReset(t *testing.T) {
	g := newU5Board(t, func(p *policy.ProjectConfig) { p.Budget = &policy.ProjectBudget{MonthEUR: 10} })
	g.setTree(func(tr *policy.Tree) { tr.Document.Budget.DayEUR = 100 })
	g.boardCard("t9", 9, "running", factoryd.GateSession, 0, nil)
	g.boardLedger("t9", time.Second, 0.40)
	now := g.base.UTC()
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	exec(t, g.pg, `INSERT INTO cap_resets (cap, repository, at, login, before_eur) VALUES ($1, '', $2, 'sebastian', 19.62), ($3, 'sf/app', $4, 'anna', 9.75)`,
		policy.CapDay, dayStart, policy.CapProject, monthStart)
	b := g.boardDigestOf()
	if len(b.Caps) != 3 || b.Caps[0].Reset != nil || b.Caps[1].Reset == nil || b.Caps[2].Reset == nil {
		t.Fatalf("Caps = %+v, want the day's and the project's reset and the month's none", b.Caps)
	}
	if r := b.Caps[1].Reset; r.Login != "sebastian" || r.BeforeEUR != 19.62 || !r.At.Equal(dayStart) {
		t.Errorf("the day's reset = %+v", r)
	}
	if r := b.Caps[2].Reset; r.Login != "anna" || r.BeforeEUR != 9.75 || !r.At.Equal(monthStart) {
		t.Errorf("the project's reset = %+v", r)
	}
	projectAt := "1 " + monthStart.Format("Jan") + " 00:00"
	if now.Day() == 1 {
		projectAt = "00:00"
	}
	want := "caps:\nmonth 0.40 of 600.00 EUR · day 0.40 of 100.00 EUR (reset 00:00 UTC by sebastian, 19.62 EUR before) · " +
		"project 0.40 of 10.00 EUR (reset " + projectAt + " UTC by anna, 9.75 EUR before)\n"
	if got := b.Render(); !strings.HasSuffix(got, want) {
		t.Fatalf("Render =\n%s\nwant it to end\n%s", got, want)
	}
}
