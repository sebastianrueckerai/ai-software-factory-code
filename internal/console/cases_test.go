package console

import (
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
)

// seatCases files the two waiting cards, each holding its one live ask, and
// beside t-a's ask the monitor's flag, which is answered by its own number.
func seatCases(t testing.TB, r *rig) factoryd.Case {
	t.Helper()
	r.set(t, "the agent asks?", kernel.Task{ID: "t-a", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 21, Objective: "Card A"},
		kernel.Task{ID: "t-b", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 22, Objective: "Card B"})
	return r.seat(t, factoryd.Case{TaskID: "t-a", Kind: casekinds.CaseMonitorFlag, StateKey: "session_no_push",
		Facts: map[string]any{"flag": "session_no_push"}}, true)
}

func getAs(r *rig, ck *http.Cookie, path string, htmx bool) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if htmx {
		req.Header.Set("HX-Request", "true")
	}
	return r.do(req, ck)
}

// A card of another project is no case of the project the route names.
func TestCaseRouteRefusesAnotherProjectsCard(t *testing.T) {
	r := newRig(t)
	flag := seatCases(t, r)
	withLinkshort(r)
	ck, _ := r.loggedIn(t)
	if rec := getAs(r, ck, "/projects/linkshort/cards/t-a/cases/"+strconv.FormatInt(flag.ID, 10), true); rec.Code != http.StatusNotFound {
		t.Errorf("t-a under linkshort = %d, want 404", rec.Code)
	}
}
