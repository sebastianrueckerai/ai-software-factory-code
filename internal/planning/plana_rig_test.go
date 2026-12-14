package planning_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// testPlan is a valid plan of four cards: the foundation, two features with
// redirects on links-api, and the integration. Its spec and three criteria
// (two tests, one invariant) are each cited by the card that works on it, the
// integration card with one item per criterion.
func testPlan() factoryd.Plan {
	return factoryd.Plan{Spec: &factoryd.Spec{Outcome: "A link shortener: links with slugs that redirect and count clicks.",
		Glossary: []string{"slug: the short key a link gets", "click: one redirect served"}},
		Summary: "The foundation first, then links and redirects, then the acceptance tests.", Criteria: []factoryd.PlanCriterion{
			{ID: "links_crud", Kind: factoryd.CriterionTest, Promise: "A link made through the API is kept.", Claim: "a link created through the API is stored", Inputs: "POST /api/links with a url", Expected: "201 and the row in the store", Suite: "internal/links", Name: "TestCreateLink"},
			{ID: "redirect_302", Kind: factoryd.CriterionTest, Promise: "A short link sends its visitor on.", Claim: "a slug redirects", Inputs: "GET /abc", Expected: "302", Suite: "internal/links", Name: "TestRedirect"},
			{ID: "all_green", Kind: factoryd.CriterionInvariant, Promise: "The existing tests stay green.", Suite: "./..."},
		}, Cards: []factoryd.PlanCard{
			{Key: "foundation", Role: factoryd.RoleFoundation, Title: "Foundation of layout, contract and schema", Why: "So every card builds on one layout and one contract.",
				Summary: "It lays out the server, the store and one end-to-end test. The test passes on the empty server.", Brief: "Lay out cmd/server, the store and one end-to-end test.",
				Directories: []string{"cmd/server", "internal/"}, Acceptance: []factoryd.PlanItem{{Criterion: "all_green", Text: "go test ./... passes with TestEndToEndHealth"}}},
			{Key: "links-api", Role: factoryd.RoleFeature, Title: "Links API", Why: "So a human can create, list and delete short links.",
				Summary: "It creates, lists and deletes links through the API. A test creates one.", Brief: "Create, list and delete links.",
				Directories: []string{"internal/links"}, Acceptance: []factoryd.PlanItem{{Criterion: "links_crud", Text: "POST /api/links answers 201"}}},
			{Key: "redirects", Role: factoryd.RoleFeature, Title: "Redirects and clicks", Why: "So a short link takes its visitor to the long one.",
				Summary: "A slug answers 302 and counts a click. A test follows one redirect.", Brief: "GET /<slug> answers 302 and counts a click.",
				DependsOn: []string{"links-api"}, Directories: []string{"internal/links"}, Acceptance: []factoryd.PlanItem{{Criterion: "redirect_302", Text: "GET /abc answers 302"}}},
			{Key: "integration", Role: factoryd.RoleIntegration, Title: "Integration through acceptance tests", Why: "So the plan's criteria hold end to end.",
				Summary: "It turns A1 to A9 into tests under acceptance/. They pass against the built service.", Brief: "Turn A1 to A9 into acceptance/ tests.",
				Directories: []string{"acceptance/", "internal/links"}, Acceptance: []factoryd.PlanItem{
					{Criterion: "all_green", Text: "go test ./... passes"},
					{Criterion: "links_crud", Text: "TestCreateLink in internal/links: POST /api/links with a url: 201 and the row in the store"},
					{Criterion: "redirect_302", Text: "TestRedirect in internal/links: GET /abc: 302"},
				}},
		}}
}

// roundOne is testPlan's first round of two: its cards without the
// integration card, which the outline's last round brings.
func roundOne() factoryd.Plan {
	p := testPlan()
	p.Round, p.Outline, p.Cards = 1, []string{"click stats", "the acceptance tests"}, p.Cards[:3]
	for i := range p.Cards {
		p.Cards[i].Round = 1
	}
	return p
}

// twoRounds is testPlan's second and last round: the three cards of round
// one, then the stats card and the integration card.
func twoRounds() factoryd.Plan {
	p := testPlan()
	p.Round = 2
	for i := range p.Cards {
		p.Cards[i].Round = 1
	}
	integration := p.Cards[3]
	integration.Round = 2
	p.Cards = append(p.Cards[:3], factoryd.PlanCard{Key: "stats", Role: factoryd.RoleFeature, Title: "Click stats", Why: "So a human sees how often a link is used.",
		Summary: "The stats endpoint answers a link's clicks. A test counts two redirects.", Brief: "GET /api/links/{id}/stats answers the clicks.",
		Directories: []string{"internal/stats"}, DependsOn: []string{"redirects"},
		Acceptance: []factoryd.PlanItem{{Criterion: "redirect_302", Text: "TestStats in internal/stats: two redirects: clicks 2"}}, Round: 2},
		integration)
	return p
}

// planned is a plan task on a world: the plan's task row, its issue on the
// fake Forgejo and its confirmed spec.
type planned struct {
	w  *world
	id string
}

var planCount = map[*world]int{}

// newPlanTask files a running plan task by author with its issue.
func (w *world) newPlanTask(author string) planned { return w.newPlanTaskBy(author, true) }

// newPlanTaskBy is newPlanTask for an author with or without standing.
func (w *world) newPlanTaskBy(author string, writer bool) planned {
	w.t.Helper()
	planCount[w]++
	if planCount[w] == 1 {
		// the rig's truncate leaves approval requests, which no foreign key ties to a task
		if _, err := w.pg.DB().ExecContext(context.Background(), `TRUNCATE approval_requests RESTART IDENTITY`); err != nil {
			w.t.Fatal(err)
		}
	}
	if _, err := w.fj.EnsureLabels(context.Background(), "linkshort", "linkshort", factoryd.ProjectIssueLabels(w.version.Processes["spec"].Tracks)); err != nil {
		w.t.Fatal(err)
	}
	id := "t-plan"
	if n := planCount[w]; n > 1 {
		id += "-" + strconv.Itoa(n)
	}
	is := w.f.AddIssue(repo, author, "Link shortener", "Build a link shortener.")
	w.create(kernel.Task{ID: id, Kind: "agent", Status: "running", Track: "plan", Process: "spec", Repository: repo,
		IssueNumber: is.Number, Author: author, AuthorWriter: writer, Priority: 2, Objective: "Link shortener\n\nBuild a link shortener."})
	return planned{w, id}
}

// confirm confirms the spec of revision n, as a human's answer does: a plan
// whose text reads alike asks no question again.
func (p planned) confirm(n int) {
	p.w.t.Helper()
	ctx := context.Background()
	if _, _, err := p.w.pg.PutPlanConfirmation(ctx, p.id, n, factoryd.PlanQuestion{Text: "Confirmation of the spec"}); err != nil {
		p.w.t.Fatal(err)
	}
	if err := p.w.pg.AnswerPlanQuestion(ctx, p.id, n, 1, factoryd.DecisionConfirm, "", "alice"); err != nil {
		p.w.t.Fatal(err)
	}
}

// store adds p, or the raw JSON when p is a json.RawMessage, as the next revision.
func (p planned) store(plan any) int {
	p.w.t.Helper()
	raw, ok := plan.(json.RawMessage)
	if !ok {
		var err error
		if raw, err = json.Marshal(plan); err != nil {
			p.w.t.Fatal(err)
		}
	}
	n, err := p.w.pg.AddPlanRevision(context.Background(), p.id, raw, fmt.Sprintf("%x", sha256.Sum256(raw)))
	if err != nil {
		p.w.t.Fatal(err)
	}
	return n
}

// request runs RequestPlan on revision n under the fixture version.
func (p planned) request(n int) factoryd.PlanRef {
	p.w.t.Helper()
	var ref factoryd.PlanRef
	if err := p.w.activity(factoryd.ActivityRequestPlan, &ref, p.id, n, int64(1)); err != nil {
		p.w.t.Fatalf("RequestPlan: %v", err)
	}
	return ref
}

// cards are the plan's filed cards by key.
func (p planned) cards() map[string]kernel.Task {
	p.w.t.Helper()
	cs, err := p.w.pg.PlanCards(context.Background(), p.id)
	if err != nil {
		p.w.t.Fatal(err)
	}
	out := map[string]kernel.Task{}
	for _, c := range cs {
		out[c.PlanKey] = c
	}
	return out
}

// edit runs the world under the fixture policy as edit changes it.
func (w *world) edit(change func(v *policy.Version)) {
	w.t.Helper()
	v := w.version
	v.Processes, v.Projects = maps.Clone(v.Processes), maps.Clone(v.Projects)
	change(&v)
	w.cfg.Policy = func() policy.Version { return v }
	w.cfg.PolicyVersion = func(context.Context, int64) (policy.Version, bool, error) { return v, true, nil }
	w.build()
}

// shape runs the world under a plan track bounded by s.
func (w *world) shape(s policy.PlanShape) {
	w.t.Helper()
	w.edit(func(v *policy.Version) {
		proc := v.Processes["spec"]
		plan := *proc.Tracks.Plan
		plan.Plan = &s
		proc.Tracks.Plan = &plan
		v.Processes["spec"] = proc
	})
}

// fileRound files round one of the plan, whose cards then merge, and returns
// the revision the next round is stored as.
func (p planned) fileRoundOne() {
	p.w.t.Helper()
	n := p.store(roundOne())
	p.confirm(n)
	if ref := p.request(n); len(ref.Refused) > 0 {
		p.w.t.Fatalf("round one refused: %q", ref.Refused)
	}
	ctx := context.Background()
	for key, c := range p.cards() {
		if err := p.w.pg.TransitionTask(ctx, c.ID, []string{"queued", "running"}, "merged"); err != nil {
			p.w.t.Fatalf("merge %s: %v", key, err)
		}
	}
}

// pin runs the world with the project's images pinned as pins.
func (w *world) pin(pins map[string]policy.ImagePin) {
	w.t.Helper()
	w.edit(func(v *policy.Version) {
		name, c, _ := v.ProjectOf(repo)
		c.Images = pins
		v.Projects[name] = c
	})
}

// timeline reads the task's timeline rows, in order.
func (w *world) timeline(id string) []map[string]any {
	w.t.Helper()
	b, err := w.objects.Get(context.Background(), "sessions/"+id+"/timeline.jsonl")
	if err != nil {
		w.t.Fatal(err)
	}
	var out []map[string]any
	for _, line := range bytes.Split(bytes.TrimSpace(b), []byte("\n")) {
		var m map[string]any
		if err := json.Unmarshal(line, &m); err == nil {
			out = append(out, m)
		}
	}
	return out
}

// events are the card's event rows as "event track by".
func (w *world) events(id string) []string {
	w.t.Helper()
	var out []string
	for _, e := range w.timeline(id) {
		if e["step"] != factoryd.StepEvent {
			continue
		}
		fields := []string{e["event"].(string)}
		for _, k := range []string{"track", "by"} {
			if v, ok := e[k]; ok {
				fields = append(fields, fmt.Sprint(v))
			}
		}
		out = append(out, strings.Join(fields, " "))
	}
	return out
}

// steps are the plan task's plan steps on its timeline.
func (p planned) steps() []string {
	p.w.t.Helper()
	var out []string
	for _, e := range p.w.timeline(p.id) {
		switch e["step"] {
		case "children_created":
			out = append(out, fmt.Sprintf("children_created %v", e["issues"]))
		case "plan_revision":
			out = append(out, fmt.Sprintf("plan_revision %v %v", e["revision"], e["cards"]))
		case "plan_invalid", "plan_refused":
			out = append(out, fmt.Sprintf("%s %v", e["step"], e["findings"]))
		case "approval_requested":
			out = append(out, fmt.Sprintf("approval_requested %v", e["revision"]))
		}
	}
	return out
}

// file stores plan as the next revision, confirms its spec and requests it,
// failing the test unless it filed its cards.
func (p planned) file(plan any) factoryd.PlanRef {
	p.w.t.Helper()
	n := p.store(plan)
	p.confirm(n)
	ref := p.request(n)
	if len(ref.Refused) > 0 || len(ref.Filed) == 0 {
		p.w.t.Fatalf("ref = %+v, want it filed", ref)
	}
	return ref
}

// deniedNotes are the decision notes of the plan task's denied approval requests.
func (p planned) deniedNotes() []string {
	p.w.t.Helper()
	all, err := p.w.pg.ApprovalRequests(context.Background(), "denied")
	if err != nil {
		p.w.t.Fatal(err)
	}
	var out []string
	for _, a := range all {
		if a.TaskID == p.id {
			out = append(out, a.DecisionNote)
		}
	}
	return out
}

func (w *world) refusedFindings(plan any) []string {
	w.t.Helper()
	p := w.newPlanTask("alice")
	n := p.store(plan)
	p.confirm(n)
	return p.request(n).Refused
}

func (w *world) laterRound(plan any) []string {
	w.t.Helper()
	p := w.newPlanTask("alice")
	p.fileRoundOne()
	n := p.store(plan)
	p.confirm(n)
	return p.request(n).Refused
}

var criterionNotCarried = func(id, name, suite string) string {
	return "plan: criterion " + id + ": its test " + name + " in " + suite + " is carried by no card: cite it in a card whose directories hold the suite, or file a card that writes its test"
}
