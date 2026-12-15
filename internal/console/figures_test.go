package console

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// Under a premium cap the Spend panel shows the premium spend against it and
// the chat's policy read names the cap. Without one there is no meter and no
// line, and the strip names the cap only once it is hit.
func TestBoardShowsThePremiumMeterUnderItsCap(t *testing.T) {
	r, ck := screenRig(t)
	r.c.clock = func() time.Time { return time.Date(2026, 11, 20, 16, 0, 0, 0, time.UTC) }
	r.ledger.premiumCap, r.ledger.premium = 50, 12.5
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req = req.WithContext(context.WithValue(req.Context(), ctxKey{}, r.readSession(t, ck)))
	d, err := r.c.boardOf(req, urlFilter(req), button(req))
	if err != nil {
		t.Fatal(err)
	}
	if d.Status.PremiumEUR != 12.5 || d.Status.PremiumCapEUR != 50 {
		t.Errorf("premium %.2f of %.2f, want 12.50 of 50", d.Status.PremiumEUR, d.Status.PremiumCapEUR)
	}
	body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String()
	for _, want := range []string{`aria-label="premium this month">25 percent</meter>`, `<span class="lbl">premium this month <span class="turn">(resets <time datetime="2026-12-01T00:00:00Z" data-layout="2 January at 15:04 MST">1 December at 01:00 CET</time>)</span></span>`} {
		if !strings.Contains(body, want) {
			t.Errorf("the board lacks %s", want)
		}
	}
	if text, err := r.c.policyText(context.Background(), actor{}); err != nil || !strings.Contains(text, "  premium month cap: 50.00 EUR (past it, premium calls run on big)\n") {
		t.Errorf("policy read = (%q, %v), want the premium cap", text, err)
	}
	r.ledger.premiumCap = 0
	if body := r.do(httptest.NewRequest(http.MethodGet, "/", nil), ck).Body.String(); strings.Contains(body, "premium this month") {
		t.Error("the board shows a premium meter without a premium cap")
	}
}

// The month meter under the policy's cap reads the enforced month spend, the
// whole factory's ledger with every outstanding hold, not the project's own
// ledger spend. A project file's own cap keeps the project's spend.
func TestMonthMeterReadsTheEnforcedSpend(t *testing.T) {
	r, ck := screenRig(t)
	r.chat.spend = []spendRow{{"sf/code", time.Now(), 45, false}, {"demo-app/demo-app", time.Now(), 3, false}}
	r.ledger.enforced = policy.Enforced{Month: 48.5}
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
