package projects_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// GET /costs sums the ledger of the days asked, both included, by day and
// kind and by task with its lines; a range that is no pair of days, runs
// backwards or spans more than 366 days is refused.
func TestTheCostsDoorSumsTheLedgerOfItsDaysAndRefusesABadRange(t *testing.T) {
	s := factorydtest.Store(t, "projects")
	if _, err := s.DB().ExecContext(t.Context(), `INSERT INTO ledger (task_id, day, kind, ref, eur) VALUES
		('t-a', '2026-12-01', 'model', 'small', 0.5), ('t-a', '2026-12-01', 'model', 'small', 0.25),
		('t-a', '2026-12-02', 'tool', 'web_scrape', 0.125), ('t-b', '2026-12-02', 'model', 'review/big', 1),
		('t-c', '2026-11-30', 'model', 'small', 4)`); err != nil {
		t.Fatal(err)
	}
	h := factoryd.CostsHandler(s)
	get := func(query string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		h(rr, httptest.NewRequest(http.MethodGet, "/costs?"+query, nil))
		return rr
	}

	rr := get("from=2026-12-01&to=2026-12-02")
	var got policy.Costs
	if err := json.Unmarshal(rr.Body.Bytes(), &got); rr.Code != http.StatusOK || err != nil {
		t.Fatalf("GET /costs = %d %s (%v)", rr.Code, rr.Body, err)
	}
	want := policy.Costs{From: "2026-12-01", To: "2026-12-02",
		Days: []policy.DayCost{
			{Day: "2026-12-01", ByKind: map[string]float64{"model": 0.75}, Total: 0.75},
			{Day: "2026-12-02", ByKind: map[string]float64{"model": 1, "tool": 0.125}, Total: 1.125}},
		Tasks: []policy.TaskCost{
			{TaskID: "t-b", EUR: 1, Lines: []policy.CostLine{{Kind: "model", Ref: "review/big", EUR: 1}}},
			{TaskID: "t-a", EUR: 0.875, Lines: []policy.CostLine{{Kind: "model", Ref: "small", EUR: 0.75}, {Kind: "tool", Ref: "web_scrape", EUR: 0.125}}}}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("costs =\n%+v\nwant\n%+v", got, want)
	}

	for _, query := range []string{"from=2026-12-1", "from=2026-12-02&to=2026-12-01", "from=2025-11-29&to=2026-12-01"} {
		if rr := get(query); rr.Code != http.StatusBadRequest {
			t.Errorf("GET /costs?%s = %d, want 400", query, rr.Code)
		}
	}
}
