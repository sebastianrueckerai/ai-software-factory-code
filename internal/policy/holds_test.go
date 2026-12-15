package policy_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// The gate reserve holds a card's budget for its gates. A session's call fits budget minus spent minus
// reserve, and its refusal names what the card spent and what the review and audit keep. A gate call keeps the full remainder, and a grant raises the ceiling by itself.
func TestGateReserveCeiling(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, spent_eur, status) VALUES ('card', 5, 4.60, 'running')`); err != nil {
		t.Fatal(err)
	}
	session := policy.HoldRequest{TaskID: "card", Kind: policy.KindModel, Ref: "small", Session: "s1", ReserveEUR: policy.DefaultGateReserveEUR,
		Bytes: 1000, Price: testPrice, DayEUR: 20, MonthEUR: 50, ProjectEUR: inf}

	// the session ceiling is the 0.40 EUR headroom less the 0.40 EUR
	// reserve, 0: the call is refused with the money stop's figures
	var r *policy.Refusal
	if _, err := policy.TakeHold(ctx, db, session, time.Now()); !errors.As(err, &r) || r.Decision != policy.RefusedBudget {
		t.Fatalf("session call at the ceiling = %v, want refused_budget", err)
	}
	for _, want := range []string{"task 0.00", "the card spent 4.60 EUR, and 0.40 EUR is held for the review and the audit"} {
		if !strings.Contains(r.Reason, want) {
			t.Errorf("session refusal = %q, want it to name %q", r.Reason, want)
		}
	}

	// the review, without the reserve, fits the same headroom; released
	// at its real cost it leaves the audit room too: both gates run
	// without a fund
	review := session
	review.Ref, review.Session, review.ReserveEUR = "review/small", "", 0
	h, err := policy.TakeHold(ctx, db, review, time.Now())
	if err != nil {
		t.Fatalf("review at the ceiling: %v", err)
	}
	cost := 0.10
	if _, err := policy.ReleaseHold(ctx, db, h, &cost, policy.Usage{}); err != nil {
		t.Fatal(err)
	}
	audit := review
	audit.Ref = "audit/small"
	h, err = policy.TakeHold(ctx, db, audit, time.Now())
	if err != nil {
		t.Fatalf("audit at the ceiling: %v", err)
	}
	cost = 0.05
	if _, err := policy.ReleaseHold(ctx, db, h, &cost, policy.Usage{}); err != nil {
		t.Fatal(err)
	}

	// the gates spent 0.15 EUR: the card spent 4.75 EUR of its 5, the
	// ceiling is 0.25 - 0.40 = -0.15, and the stop names what is left of
	// the reserve, 0.25 EUR
	if _, err := policy.TakeHold(ctx, db, session, time.Now()); !errors.As(err, &r) || r.Decision != policy.RefusedBudget {
		t.Fatalf("session call after the gates = %v, want refused_budget", err)
	}
	if !strings.Contains(r.Reason, "the card spent 4.75 EUR, and 0.25 EUR is held for the review and the audit") {
		t.Errorf("session refusal after the gates = %q, want it to name the card's spent 4.75 EUR", r.Reason)
	}

	// a grant of 1.00 EUR raises the budget, and so the session ceiling,
	// by its grant alone: the session fits, the reserve never stored nor
	// spent
	if _, err := db.ExecContext(ctx, `UPDATE tasks SET budget_eur = 6 WHERE id = 'card'`); err != nil {
		t.Fatal(err)
	}
	h, err = policy.TakeHold(ctx, db, session, time.Now())
	if err != nil {
		t.Fatalf("session call after the grant: %v", err)
	}
	if !near(h.EUR, 0.85) { // 6 - 4.75 - 0.40, the input beside the output
		t.Errorf("session hold after the grant = %.6f EUR, want 0.85: the grant alone raised the ceiling", h.EUR)
	}
}
