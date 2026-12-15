package acceptance

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/console"
)

// TestCostsSpendPerCardToday asks the agent, through the chat, for the spend per card today, over the
// store's own ledger. The costs tool sums that day's rows per card and leaves the day before out.
func TestCostsSpendPerCardToday(t *testing.T) {
	store, db := accReceiptStore(t, "acceptance_costs")
	// 2026-10-10: t-m 0.5 + 0.1; 2026-10-11: t-r 1.2 + 0.3 = 1.50 and
	// t-m 0.6 + 0.2 = 0.80, the day's total 2.30
	for _, row := range []struct {
		task, day, kind, ref string
		eur                  float64
	}{
		{"t-m", "2026-10-10", "model", "small", 0.5},
		{"t-m", "2026-10-10", "tool", "search", 0.1},
		{"t-r", "2026-10-11", "model", "big", 1.2},
		{"t-r", "2026-10-11", "model", "review/big", 0.3},
		{"t-m", "2026-10-11", "model", "small", 0.6},
		{"t-m", "2026-10-11", "tool", "search", 0.2},
	} {
		if _, err := db.Exec(`INSERT INTO ledger (task_id, day, kind, ref, eur) VALUES ($1, $2, $3, $4, $5)`,
			row.task, row.day, row.kind, row.ref, row.eur); err != nil {
			t.Fatal(err)
		}
	}
	r, path := newAcceptanceRig(t, false, func(cfg *console.Config) { cfg.Costs = store })
	ck, csrf := r.Login(t)
	r.Reply([]string{fetchCall(1, "costs", `{"by":"card","from_date":"2026-10-11","to_date":"2026-10-11"}`)},
		[]string{Say("Today: t-r 1.50, t-m 0.80, 2.30 EUR.")})
	code, body := postChat(t, r, path, ck, url.Values{"message": {"spend per card today"}, "csrf": {csrf}})
	if code != http.StatusOK {
		t.Fatalf("POST the chat = %d:\n%s", code, body)
	}
	const want = "By card 2026-10-11 to 2026-10-11, EUR:\n  t-r 1.50\n  t-m 0.80\ntotal: 2.30 EUR"
	if got := lastToolRow(t, r, login, "costs").Result; got != want {
		t.Fatalf("the costs tool answered\n%s\nwant\n%s\nevents:\n%s", got, want, strings.Join(eventsOf(t, body), "\n"))
	}
}
