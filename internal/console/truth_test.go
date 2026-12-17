package console

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cardfaces"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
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
	var p plans.Plan
	tasks := []cardfaces.BoardTask{{Task: plan}}
	for i := range 8 {
		key := fmt.Sprintf("c%d", i+1)
		p.Cards = append(p.Cards, plans.PlanCard{Key: key, Title: "Build part " + key})
		k := kernel.Task{ID: "t-" + key, Kind: "agent", Status: "queued", Repository: "sf/code", IssueNumber: int64(41 + i), Source: kernel.SourcePlan,
			Parent: plan.ID, PlanKey: key, Objective: "Build part " + key, CreatedAt: planned}
		if i < 3 {
			k.Status, k.FinishedAt = "done", &planned
		}
		tasks = append(tasks, cardfaces.BoardTask{Task: k})
	}
	raw, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	note := kernel.Task{ID: "t-note", Kind: "agent", Status: "running", Repository: "sf/code", IssueNumber: 60, Objective: "Note the plan",
		Why: "It follows #40.", CreatedAt: planned}
	r.replaceCards(t, append(tasks, cardfaces.BoardTask{Task: note})...)
	r.plan(t, plan.ID, raw, "5e1f")
	if _, err := r.pg.DB().Exec(`UPDATE plan_revisions SET created_at = $2 WHERE task_id = $1`, plan.ID, planned); err != nil {
		t.Fatal(err)
	}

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

	if _, err := r.pg.DB().Exec(`UPDATE tasks SET status = 'done', finished_at = $2 WHERE parent_task = $1`, plan.ID, planned); err != nil {
		t.Fatal(err)
	}
	body := r.do(httptest.NewRequest(http.MethodGet, "/?project="+labCodeProject.Name, nil), ck).Body.String()
	if face := faceOf(t, body, "t-plan"); !strings.Contains(face, "final d-done") || !strings.Contains(face, `<span class="it st">done</span>`) {
		t.Errorf("the plan whose 8 cards are done does not read done:\n%s", face)
	}
	if !strings.Contains(body, `<b class="n">1</b> working`) {
		t.Errorf("the status line counts the done plan working:\n%s", body)
	}
}

// A done, a failed and a closed card offer nothing on their small card: no
// button and no form, not even the Retry the failed card of a plan takes
// on its opened card.
func TestFinishedCardsOfferNothing(t *testing.T) {
	r := newRig(t)
	ck, _ := r.loggedIn(t)
	ended := time.Now().Add(-time.Hour)
	card := func(id string, n int64, status string) cardfaces.BoardTask {
		return cardfaces.BoardTask{Task: kernel.Task{ID: id, Kind: "agent", Status: status, Repository: "sf/code", IssueNumber: n, Objective: "Build part " + id,
			Why: "The board needs it.", CreatedAt: ended.Add(-time.Hour), FinishedAt: &ended}}
	}
	failed := card("t-fail", 42, "failed")
	failed.Source, failed.Parent, failed.PlanKey = kernel.SourcePlan, "t-plan", "c2"
	plan := card("t-plan", 40, "running")
	plan.Track, plan.FinishedAt = policy.TrackPlan, nil
	r.replaceCards(t, plan, card("t-done", 41, "done"), failed, card("t-closed", 43, "closed"))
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
	facts := roomyFacts(func(f *cases.CaseFacts) {
		f.Head, f.FindingTexts = "c0ffee1", map[string]string{}
		for _, text := range texts {
			id := carddigest.FindingID(text)
			f.Findings, f.AuditFindings, f.AuditConfirmable, f.FindingOrder, f.FindingTexts[id] = append(f.Findings, id), append(f.AuditFindings, id), append(f.AuditConfirmable, id), append(f.FindingOrder, id), text
		}
	})
	r.replaceCards(t, cardfaces.BoardTask{Task: kernel.Task{ID: "t-f", Kind: "agent", Status: "waiting-human", Repository: "sf/code", IssueNumber: 41,
		Objective: "Import a snapshot back", BudgetEUR: 2, CreatedAt: time.Now()}})
	seatAsk(t, r, "t-f", casekinds.CaseSessionCap, facts)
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
	if !strings.Contains(opened, `name="confirm_audit.findings" value="`+carddigest.FindingID(texts[0])+`">`) {
		t.Errorf("the box of the finding with the token does not post its id:\n%s", opened)
	}
}
