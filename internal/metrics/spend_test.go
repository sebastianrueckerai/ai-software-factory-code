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
}

// Model spend is the window's text-class model euros by class; a ref's purpose
// prefix and the old purpose aliases read as their class.
func TestModelSpendSharesByClass(t *testing.T) {
	r := reportOf(t, spendFixture(t), "sf/code")
	// big 2.0 + 0.6 + 2.2 = 4.8, small 3.0 + 1.0 = 4.0, of 8.8
	wantShares(t, "model spend", r.ModelSpend, []metrics.MixShare{{Alias: "big", Share: 480.0 / 8.8}, {Alias: "small", Share: 400.0 / 8.8}})
}

// Tokens per card is the window's audited tokens of the project's cards over
// its done cards; the chat task's calls count for none.
func TestTokensPerCardIsAMeanOverDoneCards(t *testing.T) {
	s := spendFixture(t)
	auditRow(t, s, "k1", utc(10, 1, 10, 0), "big", "", 1000, 500, 0)
	auditRow(t, s, "k2", utc(10, 8, 10, 0), "big", "", 1200, 600, 0)
	auditRow(t, s, "kp", utc(9, 20, 8, 0), "big", "", 500, 250, 0)
	auditRow(t, s, "kc", utc(10, 7, 10, 0), "small", "", 9000, 9000, 0)
	r := reportOf(t, s, "sf/code")
	// (1500 + 1800) / 3 done cards; previous 750 / 1; b6 1800 / 2 (k2, k3)
	wantFigure(t, "tokens per card", r.TokensPerCard, metrics.Figure{Value: 1100, Prev: 750, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 750, 0, 1500, 900}})
}

// Served by is the audit euros by the deployment that answered, chat calls
// included, rows without a deployment out; the fourth deployment folds into other.
func TestServedByNamesTheDeploymentsAndFoldsTheTail(t *testing.T) {
	s := spendFixture(t)
	auditRow(t, s, "k1", utc(10, 1, 10, 0), "big", "zai/glm-5.3", 0, 0, 0.90)
	auditRow(t, s, "k2", utc(10, 8, 10, 0), "big", "zai/glm-5.3", 0, 0, 0.60)
	auditRow(t, s, "k1", utc(10, 3, 9, 10), "big", "dashscope/qwen3.8-max", 0, 0, 0.10)
	auditRow(t, s, "k3", utc(10, 9, 10, 0), "small", "zai/glm-5.3-flash", 0, 0, 0.06)
	auditRow(t, s, "kc", utc(10, 7, 12, 6), "vision", "dashscope/qwen3-vl-plus", 0, 0, 0.05)
	auditRow(t, s, "k1", utc(10, 2, 8, 0), "big", "", 0, 0, 7)             // no deployment
	auditRow(t, s, "kp", utc(9, 20, 8, 0), "big", "zai/glm-5.3", 0, 0, 4)  // previous window
	auditRow(t, s, "o1", utc(10, 2, 8, 0), "big", "zai/glm-5.3", 0, 0, 40) // other project
	r := reportOf(t, s, "sf/code")
	wantShares(t, "served by", r.ServedBy, []metrics.MixShare{{Alias: "zai/glm-5.3", Share: 150.0 / 1.71}, {Alias: "dashscope/qwen3.8-max", Share: 10.0 / 1.71},
		{Alias: "zai/glm-5.3-flash", Share: 6.0 / 1.71}, {Alias: "other", Share: 5.0 / 1.71}})
}
