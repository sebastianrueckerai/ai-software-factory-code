package console

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The month meter under the policy's cap reads the enforced month spend, the
// whole factory's ledger with every outstanding hold, not the project's own
// ledger spend. A project file's own cap keeps the project's spend.
func TestMonthMeterReadsTheEnforcedSpend(t *testing.T) {
	r, ck := screenRig(t)
	r.spend(t, "sf/code", time.Now(), 45, false)
	r.spend(t, "demo-app/demo-app", time.Now(), 3, false)
	// the factory's month: 45 + 3 booked and demo-app's 0.5 held, 48.5
	r.sql(t, `INSERT INTO holds (task_id, kind, eur, expires_at) VALUES ('spend-demo-app/demo-app', 'model', 0.5, now() + interval '1 hour')`, nil)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, r.readSession(t, ck)))
	d, err := r.c.boardOf(req, urlFilter(req), button(req))
	if err != nil {
		t.Fatal(err)
	}
	if d.Status.Spend.EUR != 48.5 || d.Status.CapEUR != 50 || !d.Status.FactoryCap {
		t.Errorf("month %.2f of %.2f, factory cap %v, want 48.50 of 50 under the factory's cap", d.Status.Spend.EUR, d.Status.CapEUR, d.Status.FactoryCap)
	}
	if words := spendWords(d.Status.Spend, d.Status.CapEUR, d.Status.FactoryCap, time.Now()); !strings.Contains(words, "48.50 of 50.00 EUR") || strings.Contains(words, "the cards") {
		t.Errorf("spend words %q, want the factory's ledger without the project's split", words)
	}
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code"}}
	r.ledger.monthCaps = map[string]float64{"ai-software-factory-code": 60}
	if d, err = r.c.boardOf(req, urlFilter(req), button(req)); err != nil {
		t.Fatal(err)
	}
	if d.Status.Spend.EUR != 45 || d.Status.CapEUR != 60 || d.Status.FactoryCap {
		t.Errorf("under the file's cap: month %.2f of %.2f, factory cap %v, want 45.00 of 60, the project's own spend", d.Status.Spend.EUR, d.Status.CapEUR, d.Status.FactoryCap)
	}
}

// Under a project's own cap the agent reads the month's spend split into the cards and the chat, and the
// chat's into its own turns and the factory's judgment booked on it: 7.50 - 5.25 = 2.25 for the cards,
// 5.25 - 3.04 = 2.21 for the chat's own turns.
func TestSpendWordsSplitTheChatsOwnTurnsFromTheJudgment(t *testing.T) {
	got := spendWords(kernel.ProjectSpend{EUR: 7.5, ChatEUR: 5.25, JudgmentEUR: 3.04, AllEUR: 7.5}, 20, false, time.Now())
	want := "spend this month 7.50 of 20.00 EUR: the cards 2.25 EUR, the chat 5.25 EUR (its own turns 2.21 EUR, the factory's judgment: check-ins and card briefs 3.04 EUR)"
	if got != want {
		t.Fatalf("spendWords = %q, want %q", got, want)
	}
}
