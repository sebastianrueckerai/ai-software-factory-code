package policy_test

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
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

// A factoryd call that judges a case books its ledger row under that case, through a release
// and through the sweep of a hold its caller never released; every other row names none.
func TestAHoldBooksItsCaseOnTheLedger(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, spent_eur, status) VALUES ('chat', 10, 0, 'running')`); err != nil {
		t.Fatal(err)
	}
	req := policy.HoldRequest{TaskID: "chat", Kind: policy.KindModel, Ref: "checkin/big", CaseID: 13310,
		Bytes: 1000, Price: testPrice, DayEUR: 20, MonthEUR: 50, ProjectEUR: inf}
	h, err := policy.TakeHold(ctx, db, req, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	cost := 0.04
	if _, err := policy.ReleaseHold(ctx, db, h, &cost, policy.Usage{}); err != nil {
		t.Fatal(err)
	}
	plain := req
	plain.CaseID, plain.Ref = 0, "operator/big"
	h, err = policy.TakeHold(ctx, db, plain, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := policy.ReleaseHold(ctx, db, h, &cost, policy.Usage{}); err != nil {
		t.Fatal(err)
	}
	req.CaseID = 13313
	if _, err := policy.TakeHold(ctx, db, req, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE holds SET expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if _, err := policy.SweepHolds(ctx, db); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, `SELECT ref, case_id FROM ledger WHERE task_id = 'chat' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var ref string
		var id int64
		if err := rows.Scan(&ref, &id); err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %d", ref, id))
	}
	if want := []string{"checkin/big 13310", "operator/big 0", "checkin/big 13313"}; !slices.Equal(got, want) {
		t.Fatalf("the ledger rows = %q, want %q", got, want)
	}
}

// A check-in's call on the chat's account books its ledger row under the
// card and the session it judges, through a release and through the sweep;
// the card's model calls then hold its own row and the two booked on the
// chat for it, and another card's hold none of them.
func TestAHoldBooksItsCardOnTheLedger(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.ExecContext(ctx, `INSERT INTO tasks (id, budget_eur, spent_eur, status) VALUES ('chat', 10, 0, 'running'), ('t-card', 10, 0, 'running')`); err != nil {
		t.Fatal(err)
	}
	own := policy.HoldRequest{TaskID: "t-card", Kind: policy.KindModel, Ref: "big", Session: "s-1",
		Bytes: 1000, Price: testPrice, DayEUR: 20, MonthEUR: 50, ProjectEUR: inf}
	checkin := own
	checkin.TaskID, checkin.Ref, checkin.Session, checkin.Card, checkin.CardSession = "chat", "checkin/big", "", "t-card", "s-1"
	for _, c := range []struct {
		req policy.HoldRequest
		eur float64
	}{{own, 0.20}, {checkin, 0.04}} {
		h, err := policy.TakeHold(ctx, db, c.req, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := policy.ReleaseHold(ctx, db, h, &c.eur, policy.Usage{}); err != nil {
			t.Fatal(err)
		}
	}
	checkin.CardSession = "s-2"
	if _, err := policy.TakeHold(ctx, db, checkin, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `UPDATE holds SET expires_at = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if _, err := policy.SweepHolds(ctx, db); err != nil {
		t.Fatal(err)
	}
	rows, err := db.QueryContext(ctx, `SELECT task_id, card, card_session FROM ledger ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var task, card, session string
		if err := rows.Scan(&task, &card, &session); err != nil {
			t.Fatal(err)
		}
		got = append(got, task+" "+card+" "+session)
	}
	if want := []string{"t-card  ", "chat t-card s-1", "chat t-card s-2"}; !slices.Equal(got, want) {
		t.Fatalf("the ledger rows = %q, want %q", got, want)
	}
	calls, err := policy.ModelCalls(ctx, db, "t-card")
	if err != nil {
		t.Fatal(err)
	}
	var booked []string
	for _, c := range calls {
		booked = append(booked, c.Ref+" on "+cmp.Or(c.BookedOn, "its own"))
	}
	if want := []string{"big on its own", "checkin/big on chat", "checkin/big on chat"}; !slices.Equal(booked, want) {
		t.Errorf("the card's model calls = %q, want %q", booked, want)
	}
	if calls, err := policy.ModelCalls(ctx, db, "t-other"); err != nil || len(calls) != 0 {
		t.Errorf("another card's model calls = %v, %v, want none", calls, err)
	}
}
