package console

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// seatCases files the two waiting cards, each holding its one live ask, and
// beside t-a's ask the monitor's flag, which is answered by its own number.
func seatCases(t testing.TB, r *rig) cases.Case {
	t.Helper()
	r.set(t, "the agent asks?", kernel.Task{ID: "t-a", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 21, Objective: "Card A"},
		kernel.Task{ID: "t-b", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 22, Objective: "Card B"})
	return r.seat(t, cases.Case{TaskID: "t-a", Kind: casekinds.CaseMonitorFlag, StateKey: "session_no_push",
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

// A human's one press of Drop what cannot pass on a proof_cannot_pass ask
// names every extra promise the ask holds: the form posts their numbers
// unseen, and Act takes the drop of holdout 15, 23 and 26 on rung 3.
func TestAHumansDropPressNamesTheAsksExtraPromises(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	r.set(t, "the plan's cards cannot make 3 of its tests pass", kernel.Task{ID: "t-plan", Kind: "agent", Status: "done", Repository: "sf/code", IssueNumber: 1, Objective: "Plan"})
	seated := r.seat(t, cases.Case{TaskID: "t-plan", Kind: casekinds.CaseMonitorFlag, StateKey: "proof_cannot_pass|holdout-15 holdout-23 holdout-26",
		Facts: map[string]any{"flag": "proof_cannot_pass", "holdouts": []int{15, 23, 26}}}, true)
	drop := answerForm(t, drawer(t, r, ck, "t-plan", "overview"), cases.ActDropPromise)
	if drop.Action != "/tasks/t-plan/resolve" || drop.Values.Get("drop_promise.holdouts") != "15 23 26" {
		t.Fatalf("the drop's form is %+v, want the case's resolve posting holdouts 15 23 26", drop)
	}
	if rec := r.do(htmxPost(drop.Action, drop.Values), ck); !pressRefreshes(rec) {
		t.Fatalf("the drop by htmx = %d: %s", rec.Code, rec.Body)
	}
	got, _ := actedOnce(t, r)
	if got.CaseID != seated.ID || got.Rung != 3 || got.Res.Action != cases.ActDropPromise || !slices.Equal(got.Res.Args["holdouts"].([]int), []int{15, 23, 26}) {
		t.Fatalf("Act took %+v, want the drop of holdouts 15, 23 and 26 on case %d at rung 3", got, seated.ID)
	}
}

// A human's one press of It is fine, go on on a proof_cannot_pass ask
// names every extra promise the ask keeps, unseen, as the settle needs it.
func TestAHumansSettlePressNamesTheTestsItKeeps(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	r.set(t, "the plan's cards cannot make 2 of its tests pass", kernel.Task{ID: "t-plan", Kind: "agent", Status: "done", Repository: "sf/code", IssueNumber: 1, Objective: "Plan"})
	r.seat(t, cases.Case{TaskID: "t-plan", Kind: casekinds.CaseMonitorFlag, StateKey: "proof_cannot_pass|holdout-15 holdout-23",
		Facts: map[string]any{"flag": "proof_cannot_pass", "holdouts": []int{15, 23}}}, true)
	settle := answerForm(t, drawer(t, r, ck, "t-plan", "overview"), cases.ActSettle+"/"+cases.VariantTests)
	if settle.Label != "It is fine, go on" {
		t.Fatalf("the settle's form is %+v, want It is fine, go on", settle)
	}
	if rec := r.do(htmxPost(settle.Action, settle.Values), ck); !pressRefreshes(rec) {
		t.Fatalf("the settle by htmx = %d: %s", rec.Code, rec.Body)
	}
	got, _ := actedOnce(t, r)
	if named, _ := cases.DropHoldouts(got.Res.Args); got.Rung != 3 || got.Res.Action != cases.ActSettle || !slices.Equal(named, []int{15, 23}) {
		t.Fatalf("Act took %+v, want the settle with holdouts 15 and 23 at rung 3", got)
	}
}
