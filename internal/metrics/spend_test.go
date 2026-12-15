package metrics_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

// spendFixture seeds sf/code:
//
//	k1  done Oct 2 (b5): big 2.0 (Sep 30), review/big 0.6 and coding-cheap 3.0 (Oct 1) = 5.6
//	k2  done Oct 8 (b6): big 2.2 (Oct 7)
//	k3  done Oct 9 (b6): no spend
//	kp  done Sep 20 (b3): big 1.3 and tool web_scrape 0.20 (Sep 20) = 1.5
//	kc  the chat task, Oct 7: small 1.0, vision 0.05, tools web_scrape 0.30,
//	    web_search 0.10, fal_run 0.05, replicate_predict 0.01
func spendFixture(t *testing.T) *factoryd.PGStore {
	s := freshStore(t)
	put(t, s, card{id: "k1", repo: "sf/code", created: utc(9, 30, 8, 0), finished: utc(10, 2, 9, 0)})
	put(t, s, card{id: "k2", repo: "sf/code", created: utc(10, 7, 8, 0), finished: utc(10, 8, 9, 0)})
	put(t, s, card{id: "k3", repo: "sf/code", created: utc(10, 8, 8, 0), finished: utc(10, 9, 9, 0)})
	put(t, s, card{id: "kp", repo: "sf/code", created: utc(9, 19, 8, 0), finished: utc(9, 20, 9, 0)})
	put(t, s, card{id: "kc", repo: "sf/code", kind: "chat", status: "running"})
	ledgerRow(t, s, "k1", "2026-09-30", "model", "big", 2.0)
	ledgerRow(t, s, "k1", "2026-10-01", "model", "review/big", 0.6)
	ledgerRow(t, s, "k1", "2026-10-01", "model", "coding-cheap", 3.0)
	ledgerRow(t, s, "k2", "2026-10-07", "model", "big", 2.2)
	ledgerRow(t, s, "kp", "2026-09-20", "model", "big", 1.3)
	ledgerRow(t, s, "kp", "2026-09-20", "tool", "web_scrape", 0.20)
	ledgerRow(t, s, "kc", "2026-10-07", "model", "small", 1.0)
	ledgerRow(t, s, "kc", "2026-10-07", "model", "vision", 0.05)
	ledgerRow(t, s, "kc", "2026-10-07", "tool", "web_scrape", 0.30)
	ledgerRow(t, s, "kc", "2026-10-07", "tool", "web_search", 0.10)
	ledgerRow(t, s, "kc", "2026-10-07", "tool", "fal_run", 0.05)
	ledgerRow(t, s, "kc", "2026-10-07", "tool", "replicate_predict", 0.01)
	put(t, s, card{id: "o1", repo: "sf/other", created: utc(10, 1, 8, 0), finished: utc(10, 2, 9, 0)})
	ledgerRow(t, s, "o1", "2026-10-02", "model", "big", 99)
	return s
}

// Spend is the project's ledger euros per week, chat included, the last
// bucket answering and the one before it the previous.
func TestSpendIsTheLedgerPerWeekChatIncluded(t *testing.T) {
	r := reportOf(t, spendFixture(t), "sf/code")
	// b6: k2 2.2 + chat 1.0 + 0.05 + 0.46 = 3.71; b5: k1 5.6; b3: kp 1.5
	wantFigure(t, "spend", r.Spend, metrics.Figure{Value: 3.71, Prev: 5.6, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 1.5, 0, 5.6, 3.71}})
}

// Per card is the median of the window's done cards' whole ledger totals.
func TestPerCardIsTheMedianOfLedgerTotals(t *testing.T) {
	r := reportOf(t, spendFixture(t), "sf/code")
	// totals 5.6, 2.2 and 0 -> 2.2; b6 holds 2.2 and 0 -> 1.1
	wantFigure(t, "per card", r.PerCard, metrics.Figure{Value: 2.2, Prev: 1.5, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 1.5, 0, 5.6, 1.1}})
}

// Tool spend is the tool rows plus the model rows of a class that is no text
// class; the mix names the top three and folds the rest into other.
func TestToolSpendAndMixSplitToolsFromTextModels(t *testing.T) {
	r := reportOf(t, spendFixture(t), "sf/code")
	wantFigure(t, "tool spend", r.ToolSpend, metrics.Figure{Value: 0.51, Prev: 0, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0.2, 0, 0, 0.51}})
	// scrape 0.30, search 0.10, fal_run 0.05 and vision 0.05 (after fal_run by name), replicate 0.01
	wantShares(t, "tool mix", r.ToolMix, []metrics.MixShare{{Alias: "web_scrape", Share: 3000.0 / 51}, {Alias: "web_search", Share: 1000.0 / 51},
		{Alias: "fal_run", Share: 500.0 / 51}, {Alias: "other", Share: 600.0 / 51}})
	// big 2.0 + 0.6 + 2.2 = 4.8, small 3.0 + 1.0 = 4.0, of 8.8
	wantShares(t, "model spend", r.ModelSpend, []metrics.MixShare{{Alias: "big", Share: 480.0 / 8.8}, {Alias: "small", Share: 400.0 / 8.8}})
}
