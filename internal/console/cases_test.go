package console

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

func seatCases(r *rig) {
	r.tasks.set("the agent asks?", kernel.Task{ID: "t-a", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 21, Objective: "Card A"},
		kernel.Task{ID: "t-b", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 22, Objective: "Card B"})
	opened := time.Now().Add(-3 * time.Hour)
	at := func(id int64, task, problem string, d time.Duration) factoryd.Case {
		return factoryd.Case{ID: id, TaskID: task, Kind: factoryd.CaseOther, Status: factoryd.CaseAtHuman, Problem: problem, OpenedAt: opened.Add(d)}
	}
	// a card holds one live ask, and beside it the monitor's flags, which
	// are answered by their own number
	flag := func(id int64, task, name string, d time.Duration) factoryd.Case {
		k := at(id, task, "", d)
		k.Kind, k.Facts = factoryd.CaseMonitorFlag, map[string]any{"flag": name}
		return k
	}
	r.openCases = map[string][]factoryd.Case{
		"t-a": {flag(1, "t-a", "session_no_push", 0), flag(2, "t-a", "wait_over_bound", time.Hour), at(3, "t-a", "ask three", 2*time.Hour)},
		"t-b": {at(4, "t-b", "ask b", 150*time.Minute)},
	}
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
	seatCases(r)
	withLinkshort(r)
	ck, _ := r.loggedIn(t)
	if rec := getAs(r, ck, "/projects/linkshort/cards/t-a/cases/1", true); rec.Code != http.StatusNotFound {
		t.Errorf("t-a under linkshort = %d, want 404", rec.Code)
	}
}
