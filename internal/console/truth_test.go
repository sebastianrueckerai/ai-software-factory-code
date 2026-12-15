package console

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A plan that is done planning while some of its cards are queued reads a count of cards done,
// never "done". It reads so on its small card, its opened card and every reference, and reads done
// once all cards are done.
func TestAPlanWithOpenCardsIsNotDone(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	planned := time.Now().Add(-time.Hour)
	plan := kernel.Task{ID: "t-plan", Kind: "agent", Track: policy.TrackPlan, Status: "done", Repository: "sf/code", IssueNumber: 40, PlanName: "one face",
		Objective: "Plan one face\n\nOne face for every card.", Why: "Every card shows one face.", CreatedAt: planned.Add(-time.Hour), FinishedAt: &planned}
	var p factoryd.Plan
	tasks := []factoryd.BoardTask{{Task: plan}}
	for i := range 8 {
		key := fmt.Sprintf("c%d", i+1)
		p.Cards = append(p.Cards, factoryd.PlanCard{Key: key, Title: "Build part " + key})
		k := kernel.Task{ID: "t-" + key, Kind: "agent", Status: "queued", Repository: "sf/code", IssueNumber: int64(41 + i), Source: kernel.SourcePlan,
			Parent: plan.ID, PlanKey: key, Objective: "Build part " + key, CreatedAt: planned}
		if i < 3 {
			k.Status, k.FinishedAt = "done", &planned
		}
		tasks = append(tasks, factoryd.BoardTask{Task: k})
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	r.tasks.plans = map[string][]factoryd.PlanRevision{plan.ID: {{TaskID: plan.ID, Revision: 1, Plan: raw, CreatedAt: planned}}}
	note := kernel.Task{ID: "t-note", Kind: "agent", Status: "running", Repository: "sf/code", IssueNumber: 60, Objective: "Note the plan",
		Why: "It follows #40.", CreatedAt: planned}
	r.tasks.tasks = append(tasks, factoryd.BoardTask{Task: note})

	const state = `<span class="st st-running"><i class="dot" aria-hidden="true"></i>3 of 8 cards done</span>`
	if body := r.do(httptest.NewRequest(http.MethodGet, "/?project="+labCodeProject.Name, nil), ck).Body.String(); !strings.Contains(body, `<b class="n">2</b> working`) {
		t.Errorf("the status line does not count the plan and t-note working:\n%s", body)
	}
	face := smallCard(t, r, ck, "t-plan")
	if !strings.Contains(face, state) || strings.Contains(face, " final") || !strings.Contains(face, `<span class="why">Every card shows one face.</span>`) {
		t.Errorf("the plan's small card does not read 3 of 8 cards done as running work with its why line:\n%s", face)
	}
	if opened := drawer(t, r, ck, "t-plan", "overview"); !strings.Contains(opened, "3 of 8 cards done</span>") || strings.Contains(opened, ">done<") {
		t.Errorf("the plan's opened card does not read 3 of 8 cards done:\n%s", opened)
	}
	if ref := smallCard(t, r, ck, "t-note"); !strings.Contains(ref, `<span class="ref-of">(Plan one face, 3 of 8 cards done)</span>`) {
		t.Errorf("a reference to the plan does not read 3 of 8 cards done:\n%s", ref)
	}

	for i := range r.tasks.tasks {
		if r.tasks.tasks[i].Parent == plan.ID {
			r.tasks.tasks[i].Status, r.tasks.tasks[i].FinishedAt = "done", &planned
		}
	}
	body := r.do(httptest.NewRequest(http.MethodGet, "/?project="+labCodeProject.Name, nil), ck).Body.String()
	if face := faceOf(t, body, "t-plan"); !strings.Contains(face, "final d-done") || !strings.Contains(face, `<span class="it st">done</span>`) {
		t.Errorf("the plan whose 8 cards are done does not read done:\n%s", face)
	}
	if !strings.Contains(body, `<b class="n">1</b> working`) {
		t.Errorf("the status line counts the done plan working:\n%s", body)
	}
}

// Work runs on a card while its newest helper task runs, and only then. The status line counts it
// working, a done plan whose prover is queued reads done, and a queued card whose screening runs
// reads screening.
func TestACardWorksWhileItsHelperRuns(t *testing.T) {
	statusOf := func(r *rig, id, status string) {
		r.tasks.mu.Lock()
		defer r.tasks.mu.Unlock()
		for i := range r.tasks.tasks {
			if r.tasks.tasks[i].ID == id {
				r.tasks.tasks[i].Status = status
			}
		}
	}
	r, ck, _ := helperRig(t)
	statusOf(r, "t-prove", "queued")
	body := getPage(r, ck, "/").Body.String()
	if face := faceOf(t, body, "t-plan"); !strings.Contains(face, "final d-done") || !strings.Contains(face, `<span class="it st">done</span>`) {
		t.Errorf("the done plan whose prover is queued does not read done:\n%s", face)
	}
	if !strings.Contains(body, `<b class="n">2</b> working`) {
		t.Errorf("the status line counts the done plan whose prover is queued working")
	}

	r, ck, _ = helperRig(t)
	statusOf(r, "t-d", "queued")
	body = getPage(r, ck, "/").Body.String()
	if face := faceOf(t, body, "t-d"); !strings.Contains(face, `<span class="st st-running"><i class="dot" aria-hidden="true"></i>screening</span>`) {
		t.Errorf("the queued card whose screening runs does not read screening as running work:\n%s", face)
	}
	if !strings.Contains(body, `<b class="n">3</b> working`) {
		t.Errorf("the status line does not count t-c, the queued t-d whose screening runs and the plan whose prover runs working")
	}
}

// A done, a failed and a closed card offer nothing on their small card: no
// button and no form, not even the Retry the failed card of a plan takes
// on its opened card.
func TestFinishedCardsOfferNothing(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	ended := time.Now().Add(-time.Hour)
	card := func(id string, n int64, status string) factoryd.BoardTask {
		return factoryd.BoardTask{Task: kernel.Task{ID: id, Kind: "agent", Status: status, Repository: "sf/code", IssueNumber: n, Objective: "Build part " + id,
			Why: "The board needs it.", CreatedAt: ended.Add(-time.Hour), FinishedAt: &ended}}
	}
	failed := card("t-fail", 42, "failed")
	failed.Source, failed.Parent, failed.PlanKey = kernel.SourcePlan, "t-plan", "c2"
	plan := card("t-plan", 40, "running")
	plan.Track, plan.FinishedAt = policy.TrackPlan, nil
	r.tasks.tasks = []factoryd.BoardTask{plan, card("t-done", 41, "done"), failed, card("t-closed", 43, "closed")}
	if opened := drawer(t, r, ck, "t-fail", "overview"); !strings.Contains(otherActionsOf(t, opened), "Try the failed card again") {
		t.Fatalf("the failed card's opened card does not offer its retry:\n%s", opened)
	}
	for _, id := range []string{"t-done", "t-fail", "t-closed"} {
		face := smallCard(t, r, ck, id)
		if !strings.Contains(face, " final ") || strings.Contains(face, "<button") || strings.Contains(face, "<form") {
			t.Errorf("the finished card %s offers something on its small card:\n%s", id, face)
		}
	}
}

// A finding's text reaches the page only through the face's scrubber: a quoted token is masked and
// a link to a disallowed host is defanged. This holds on the small and opened card, in the list of
// findings and in the box that clears one.
func TestFindingsPassTheFaceScrubber(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	const token, outside = "abc123def456ghi789jkl012mno345", "https://evil.example/log"
	texts := []string{"the client sends Authorization: Bearer " + token, "the [log](" + outside + ") shows it"}
	facts := roomyFacts(func(f *factoryd.CaseFacts) {
		f.Head, f.FindingTexts = "c0ffee1", map[string]string{}
		for _, text := range texts {
			id := factoryd.FindingID(text)
			f.Findings, f.AuditFindings, f.AuditConfirmable, f.FindingOrder, f.FindingTexts[id] = append(f.Findings, id), append(f.AuditFindings, id), append(f.AuditConfirmable, id), append(f.FindingOrder, id), text
		}
	})
	r.tasks.tasks = []factoryd.BoardTask{{Task: kernel.Task{ID: "t-f", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 41,
		Objective: "Import a snapshot back", BudgetEUR: 2, CreatedAt: time.Now()}, AskCase: 1}}
	seatAsk(r, "t-f", factoryd.CaseSessionCap, facts)
	opened := drawer(t, r, ck, "t-f", "overview")
	if !strings.Contains(opened, "<h4>The 2 open findings</h4>") {
		t.Fatalf("the opened card lists no findings:\n%s", opened)
	}
	for name, page := range map[string]string{"the small card": smallCard(t, r, ck, "t-f"), "the opened card": opened} {
		if strings.Contains(page, token) || strings.Contains(page, outside) || strings.Contains(page, `href="https://evil`) {
			t.Errorf("%s shows the token or a link to an outside host:\n%s", name, page)
		}
	}
	// the box that clears a finding posts its id, no text of it
	if !strings.Contains(opened, `name="confirm_audit.findings" value="`+factoryd.FindingID(texts[0])+`">`) {
		t.Errorf("the box of the finding with the token does not post its id:\n%s", opened)
	}
}

// Each box of "Clear the audit's findings" posts its finding's id, even for findings that differ
// only in their token. The press hands Act the ids ticked, and the labels show no token.
func TestAuditBoxesPostEachFindingsID(t *testing.T) {
	r := newRig(t)
	ck, s := r.loggedIn(t)
	first := "ghp_" + strings.Repeat("a", 36) + " sits in acceptance/rig_test.go"
	tokenA, tokenB := "the client sends ghp_"+strings.Repeat("b", 36)+" at rig_test.go:4", "the client sends ghp_"+strings.Repeat("c", 36)+" at rig_test.go:4"
	texts := []string{first, tokenA, tokenB}
	r.tasks.tasks = []factoryd.BoardTask{{Task: kernel.Task{ID: "t-f", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 41,
		Objective: "Import a snapshot back", BudgetEUR: 2, CreatedAt: time.Now()}, AskCase: 1}}
	seatAsk(r, "t-f", factoryd.CaseSessionCap, roomyFacts(func(f *factoryd.CaseFacts) {
		f.Head, f.FindingTexts = "c0ffee1", map[string]string{}
		for _, text := range texts {
			id := factoryd.FindingID(text)
			f.Findings, f.AuditFindings, f.AuditConfirmable, f.FindingOrder, f.FindingTexts[id] = append(f.Findings, id), append(f.AuditFindings, id), append(f.AuditConfirmable, id), append(f.FindingOrder, id), text
		}
	}))
	opened := drawer(t, r, ck, "t-f", "overview")
	for _, text := range texts {
		if !strings.Contains(opened, `name="confirm_audit.findings" value="`+factoryd.FindingID(text)+`">`) {
			t.Errorf("no box posts the id of %q:\n%s", text, opened)
		}
	}
	if strings.Contains(opened, "ghp_") || strings.Contains(opened, `name="confirm_audit.findings" value=""`) {
		t.Errorf("a box shows a token or posts nothing:\n%s", opened)
	}
	rec := r.do(post("/tasks/t-f/resolve", url.Values{"csrf": {s.csrf}, "case_id": {"1"}, "action": {factoryd.ActConfirmAudit},
		"confirm_audit.findings": {factoryd.FindingID(first), factoryd.FindingID(tokenB)}, "confirm_audit.note": {"The rig's fakes."}}), ck)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("the clearing = %d: %s", rec.Code, rec.Body)
	}
	if got, _ := actedOnce(t, r); got.Res.Args["findings"] != factoryd.FindingID(first)+"\n"+factoryd.FindingID(tokenB) {
		t.Fatalf("Act took %+v, want the ids of the two ticked findings", got.Res)
	}
}

// A plan whose revision or whose cards could not be read does not read
// done: its state says it could not be read, and the board says what it
// could not read.
func TestAPlanWhoseCardsCannotBeReadIsNotDone(t *testing.T) {
	for _, tc := range []struct {
		name    string
		store   func(*fakeTasks) Tasks
		problem string
	}{
		{"its cards", func(s *fakeTasks) Tasks { return unreadPlanCards{s} }, "the cards of plan t-plan could not be read"},
		{"its revision", func(s *fakeTasks) Tasks { return unreadPlanRevision{s} }, "the plan of t-plan could not be read"},
	} {
		r := newRig(t)
		ck, _ := r.loggedIn(t)
		planned := time.Now().Add(-time.Hour)
		plan := kernel.Task{ID: "t-plan", Kind: "agent", Track: policy.TrackPlan, Status: "done", Repository: "sf/code", IssueNumber: 40,
			Objective: "Plan one face", Why: "Every card shows one face.", CreatedAt: planned, FinishedAt: &planned}
		raw, err := json.Marshal(factoryd.Plan{Cards: []factoryd.PlanCard{{Key: "c1", Title: "Build part c1"}}})
		if err != nil {
			t.Fatal(err)
		}
		r.tasks.plans = map[string][]factoryd.PlanRevision{plan.ID: {{TaskID: plan.ID, Revision: 1, Plan: raw, CreatedAt: planned}}}
		r.tasks.tasks = []factoryd.BoardTask{{Task: plan}}
		r.c.cfg.Tasks = tc.store(r.tasks)
		body := r.do(httptest.NewRequest(http.MethodGet, "/?project="+labCodeProject.Name, nil), ck).Body.String()
		face := faceOf(t, body, "t-plan")
		if strings.Contains(face, ">done<") || strings.Contains(face, " final") || !strings.Contains(face, "its state could not be read</span>") {
			t.Errorf("%s: the plan whose state could not be read reads otherwise:\n%s", tc.name, face)
		}
		if !strings.Contains(body, tc.problem) {
			t.Errorf("%s: the board does not say %q", tc.name, tc.problem)
		}
	}
}

// unreadPlanCards is the rig's store whose read of a plan's cards fails.
type unreadPlanCards struct{ *fakeTasks }

func (unreadPlanCards) PlanCards(context.Context, string) ([]kernel.Task, error) {
	return nil, errors.New("the store did not answer")
}

// unreadPlanRevision is the rig's store whose read of a plan's revision
// fails.
type unreadPlanRevision struct{ *fakeTasks }

func (unreadPlanRevision) PlanRevision(context.Context, string, int) (factoryd.PlanRevision, bool, error) {
	return factoryd.PlanRevision{}, false, errors.New("the store did not answer")
}
