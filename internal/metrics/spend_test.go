package metrics_test

import (
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/metrics"
)

// Spend is the project's ledger euros per week, chat included, the last
// bucket answering and the one before it the previous.
func TestSpendIsTheLedgerPerWeekChatIncluded(t *testing.T) {
	r := reportOf(t, world(t), "sf/code")
	// b6: k2 2.2 + chat 1.0 + 0.05 + 0.46 = 3.71; b5: k1 5.6; b3: kp 1.5
	same(t, "spend", r.Spend, metrics.Figure{Value: 3.71, Prev: 5.6, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 1.5, 0, 5.6, 3.71}})
}

// Per card is the median of the window's done cards' whole ledger totals.
func TestPerCardIsTheMedianOfLedgerTotals(t *testing.T) {
	r := reportOf(t, world(t), "sf/code")
	// totals 5.6, 2.2 and 0 -> 2.2; b6 holds 2.2 and 0 -> 1.1
	same(t, "per card", r.PerCard, metrics.Figure{Value: 2.2, Prev: 1.5, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 1.5, 0, 5.6, 1.1}})
}

// Tool spend is the tool rows plus the model rows of a class that is no text
// class; the mix names the top three and folds the rest into other.
func TestToolSpendAndMixSplitToolsFromTextModels(t *testing.T) {
	r := reportOf(t, world(t), "sf/code")
	same(t, "tool spend", r.ToolSpend, metrics.Figure{Value: 0.51, Prev: 0, Has: true, PrevHas: true, Weeks: [7]float64{0, 0, 0, 0.2, 0, 0, 0.51}})
	// scrape 0.30, search 0.10, fal_run 0.05 and vision 0.05 (after fal_run by name), replicate 0.01
	same(t, "tool mix", r.ToolMix, []metrics.MixShare{{Alias: "web_scrape", Share: 3000.0 / 51}, {Alias: "web_search", Share: 1000.0 / 51},
		{Alias: "fal_run", Share: 500.0 / 51}, {Alias: "other", Share: 600.0 / 51}})
	// big 2.0 + 0.6 + 2.2 = 4.8, small 3.0 + 1.0 = 4.0, of 8.8
	same(t, "model spend", r.ModelSpend, []metrics.MixShare{{Alias: "big", Share: 480.0 / 8.8}, {Alias: "small", Share: 400.0 / 8.8}})
}
