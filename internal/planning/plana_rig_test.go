package planning_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/alerts"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// testPlan is a valid plan of four cards: the foundation, two features with
// redirects on links-api, and the integration. Its spec and three criteria
// (two tests, one invariant) are each cited by the card that works on it, the
// integration card with one item per criterion.
func testPlan() plans.Plan {
	return plans.Plan{Spec: &plans.Spec{Outcome: "A link shortener: links with slugs that redirect and count clicks.",
		Glossary: []string{"slug: the short key a link gets", "click: one redirect served"}, RulesOff: []string{}},
		Summary: "The foundation first, then links and redirects, then the acceptance tests.", Criteria: []plans.PlanCriterion{
			{ID: "links_crud", Kind: plans.CriterionTest, Promise: "A link made through the API is kept.", Claim: "a link created through the API is stored", Inputs: "POST /api/links with a url", Expected: "201 and the row in the store", Suite: "internal/links", Name: "TestCreateLink"},
			{ID: "redirect_302", Kind: plans.CriterionTest, Promise: "A short link sends its visitor on.", Claim: "a slug redirects", Inputs: "GET /abc", Expected: "302", Suite: "internal/links", Name: "TestRedirect"},
			{ID: "all_green", Kind: plans.CriterionInvariant, Promise: "The existing tests stay green.", Suite: "./..."},
		}, Cards: []plans.PlanCard{
			{Key: "foundation", Role: kernel.RoleFoundation, Title: "Foundation of layout, contract and schema", Why: "So every card builds on one layout and one contract.",
				Summary: "It lays out the server, the store and one end-to-end test. The test passes on the empty server.", Brief: "Lay out cmd/server, the store and one end-to-end test.",
				Directories: []string{"cmd/server", "internal/"}, Acceptance: []plans.PlanItem{{Criterion: "all_green", Text: "go test ./... passes with TestEndToEndHealth"}}},
			{Key: "links-api", Role: kernel.RoleFeature, Title: "Links API", Why: "So a human can create, list and delete short links.",
				Summary: "It creates, lists and deletes links through the API. A test creates one.", Brief: "Create, list and delete links.",
				Directories: []string{"internal/links"}, Acceptance: []plans.PlanItem{{Criterion: "links_crud", Text: "POST /api/links answers 201"}}},
			{Key: "redirects", Role: kernel.RoleFeature, Title: "Redirects and clicks", Why: "So a short link takes its visitor to the long one.",
				Summary: "A slug answers 302 and counts a click. A test follows one redirect.", Brief: "GET /<slug> answers 302 and counts a click.",
				DependsOn: []string{"links-api"}, Directories: []string{"internal/links"}, Acceptance: []plans.PlanItem{{Criterion: "redirect_302", Text: "GET /abc answers 302"}}},
			{Key: "integration", Role: kernel.RoleIntegration, Title: "Integration through acceptance tests", Why: "So the plan's criteria hold end to end.",
				Summary: "It turns A1 to A9 into tests under acceptance/. They pass against the built service.", Brief: "Turn A1 to A9 into acceptance/ tests.",
				Directories: []string{"acceptance/", "internal/links"}},
		}}
}

// stageOne is testPlan as the first of two stages, links: its four cards
// and its three criteria carry the stage's stamp.
func stageOne() plans.Plan {
	p := testPlan()
	p.OrderWhy, p.Stage = "The stats count the clicks the links serve.", "links"
	p.Stages = []plans.Stage{{ID: "links", Title: "Links and redirects", Summary: "Short links that redirect."},
		{ID: "stats", Title: "Click stats", Summary: "A link's clicks, counted.", After: []string{"links"}}}
	for i := range p.Cards {
		p.Cards[i].Stage = "links"
	}
	for i := range p.Criteria {
		p.Criteria[i].Stage = "links"
	}
	return p
}

// twoStages is stageOne's second stage, stats: the four cards of links,
// then the stats card and stats' own integration card, which cites every
// criterion of the plan, stats_count of the stage among them.
func twoStages() plans.Plan {
	p := stageOne()
	p.Stage = "stats"
	p.Criteria = append(p.Criteria, plans.PlanCriterion{ID: "stats_count", Kind: plans.CriterionTest, Promise: "A link shows how often it was followed.", Claim: "a link's stats count its redirects",
		Inputs: "two redirects of /abc", Expected: "clicks 2", Suite: "internal/stats", Name: "TestStats", Stage: "stats"})
	integration := p.Cards[3]
	integration.Key, integration.Stage = "integration-stats", "stats"
	integration.Acceptance = append(slices.Clone(integration.Acceptance), plans.PlanItem{Criterion: "stats_count", Text: "TestStats in internal/stats: two redirects: clicks 2"})
	p.Cards = append(p.Cards, plans.PlanCard{Key: "stats", Role: kernel.RoleFeature, Title: "Click stats", Why: "So a human sees how often a link is used.",
		Summary: "The stats endpoint answers a link's clicks. A test counts two redirects.", Brief: "GET /api/links/{id}/stats answers the clicks.",
		Directories: []string{"internal/stats"}, Acceptance: []plans.PlanItem{{Criterion: "stats_count", Text: "TestStats in internal/stats: two redirects: clicks 2"}}, Stage: "stats"},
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
	w.ensureLabels(w.version.Processes["spec"].Tracks)
	id := "t-plan"
	if n := planCount[w]; n > 1 {
		id += "-" + strconv.Itoa(n)
	}
	is := w.f.AddIssue(repo, author, "Link shortener", "Build a link shortener.")
	w.create(kernel.Task{ID: id, Kind: "agent", Status: "running", Track: "plan", Process: "spec", Repository: repo,
		IssueNumber: is.Number, Author: author, AuthorWriter: writer, Priority: 2, Objective: "Link shortener\n\nBuild a link shortener."})
	return planned{w, id}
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

// atAutonomy runs the world with project linkshort at autonomy: a project
// at full auto is autonomous with the merge rule auto.
func (w *world) atAutonomy(autonomy string) {
	w.t.Helper()
	w.edit(func(v *policy.Version) {
		name, p, ok := v.ProjectOf(repo)
		if !ok {
			w.t.Fatalf("no project for %s", repo)
		}
		p.Autonomy, p.MergeRule = autonomy, policy.MergeHuman
		if autonomy == policy.AutonomyFullAuto {
			p.Autonomy, p.MergeRule = policy.AutonomyAutonomous, policy.MergeAuto
		}
		v.Projects[name] = p
	})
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

// fileStageOne files the plan's first stage, whose cards then merge.
func (p planned) fileStageOne() {
	p.w.t.Helper()
	n := p.store(stageOne())
	p.w.confirmSpec(p.id, n)
	if ref := p.w.mustRequest(p.id, n); len(ref.Refused) > 0 {
		p.w.t.Fatalf("stage one refused: %q", ref.Refused)
	}
	ctx := context.Background()
	for key, c := range p.cards() {
		if err := p.w.pg.TransitionTask(ctx, c.ID, []string{"queued", "running"}, "merged"); err != nil {
			p.w.t.Fatalf("merge %s: %v", key, err)
		}
	}
}

// events are the card's event rows as "event track by".
func (w *world) events(id string) []string {
	w.t.Helper()
	var out []string
	for _, e := range w.timeline(id) {
		if e["step"] != alerts.StepEvent {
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

// file stores plan as the next revision, confirms its spec and requests it,
// failing the test unless it filed its cards.
func (p planned) file(plan any) plans.PlanRef {
	p.w.t.Helper()
	n := p.store(plan)
	p.w.confirmSpec(p.id, n)
	ref := p.w.mustRequest(p.id, n)
	if len(ref.Refused) > 0 || len(ref.Filed) == 0 {
		p.w.t.Fatalf("ref = %+v, want it filed", ref)
	}
	return ref
}

func (w *world) refusedFindings(plan any) []string {
	w.t.Helper()
	p := w.newPlanTask("alice")
	n := p.store(plan)
	p.w.confirmSpec(p.id, n)
	return p.w.mustRequest(p.id, n).Refused
}

func (w *world) laterStage(plan any) []string {
	w.t.Helper()
	p := w.newPlanTask("alice")
	p.fileStageOne()
	n := p.store(plan)
	p.w.confirmSpec(p.id, n)
	return p.w.mustRequest(p.id, n).Refused
}

var criterionNotCarried = func(id, name, suite string) string {
	return "plan: criterion " + id + ": its test " + name + " in " + suite + " is carried by no card: the card that writes it cites the criterion and lists a directory holding " + suite + ". " +
		"Cite it on such a card of the stage, or, when only the assembled feature can pass it, cite it on no other card of the stage and list the directory on the integration card, which then writes it"
}

// whiteboardCard is one card of the whiteboard plan, before its brief is
// written out.
type whiteboardCard struct {
	key, role, title, why, summary, intro string
	dirs, deps, cites                     []string
}

var whiteboardCards = []whiteboardCard{
	{"foundation", "foundation", "Foundation of the board server and its client", "So every card builds on one server, one store and one client shell.",
		"It lays out the server, the board store, the web client shell and one end-to-end test. The test loads an empty board.",
		"Lay out the whiteboard: a Go server under cmd/whiteboard, the board store under internal/, and the web client shell under web/.",
		[]string{"cmd/whiteboard", "internal/", "web/"}, nil, []string{"api_green"}},
	{"board-api", "feature", "Board API with boards and notes", "So a human can create a board and keep its notes across reloads.",
		"It serves boards and their notes through a JSON API backed by the store. Tests create a board, add notes and reload it.",
		"Build the board API: create, read, rename and delete a board, and add, move and delete its notes.",
		[]string{"internal/board"}, nil, []string{"board_crud", "note_move"}},
	{"notes", "feature", "Sticky notes with colors and sizes", "So a human can tell notes apart at a glance.",
		"It gives each note a color from a fixed palette and a size. A test stores every color and reads it back.",
		"Build the sticky notes: a note has text, a color from the palette, a size and a position on the board.",
		[]string{"internal/notes"}, []string{"board-api"}, []string{"sticky_colors"}},
	{"history", "feature", "Undo and redo of board changes", "So a human can take back a slip without losing work.",
		"It keeps the last fifty changes of a board and undoes or redoes them in order. A test undoes fifty moves.",
		"Build the history: every change to a board is a command with its inverse, kept in a bounded stack per board.",
		[]string{"internal/history"}, []string{"notes"}, []string{"undo_depth"}},
	{"sync", "feature", "Live sync between two clients", "So two humans on one board see each other's notes at once.",
		"It pushes every change of a board to the other clients over a websocket. A test runs two clients on one board.",
		"Build the live sync: the server fans each stored change out to every client that has the board open.",
		[]string{"internal/sync"}, []string{"board-api"}, []string{"live_sync"}},
	{"export", "feature", "Export of a board as an image", "So a human can share a board with someone who has no account.",
		"It renders a board to a PNG at its own size. A test exports a board of three notes and checks the image size.",
		"Build the export: render the board's notes onto an image of the board's bounds and serve it as a download.",
		[]string{"internal/export"}, []string{"board-api", "notes"}, []string{"export_png"}},
	{"toolbar-ux", "feature", "Toolbar for notes, colors and undo", "So a human reaches every action of the board in one click.",
		"It adds the toolbar to the web client: new note, color, undo, redo and export. The web build stays green.",
		"Build the toolbar in the web client: one button per action, each with a label, a shortcut and a disabled state.",
		[]string{"web/"}, []string{"history"}, []string{"web_build", "toolbar_feel"}},
	{"integration", "integration", "Integration through acceptance tests", "So the plan's criteria hold end to end.",
		"It turns the criteria into tests under acceptance/. They pass against the built server and client.",
		"Turn every criterion of the plan into an acceptance test under acceptance/ that runs against the built server.",
		[]string{"acceptance/", "internal/board"}, nil, []string{"board_crud", "note_move", "sticky_colors", "undo_depth", "live_sync", "export_png", "api_green", "web_build", "toolbar_feel", "demo_ok"}},
}

// whiteboardSteps are the work lines a whiteboard brief is written from.
var whiteboardSteps = []string{
	"keep the change small and readable: one type per concept, one file per type, and the tests beside the code they test.",
	"store the state through the board store's interface only, so the tests can run on the store in memory and the server on the real one.",
	"answer every request with JSON in the shape the client already reads, and return a clear error with its status for a request it refuses.",
	"name each handler after what it does for the human, and log one line per request with the board's id and the time it took.",
	"write the test first, watch it fail for the right reason, then write the code that makes it pass, and keep the test fast.",
	"bound every list the client can grow: a board holds at most five hundred notes, and a note's text at most two thousand characters.",
	"keep the client's state in one place and render from it, so an undo or a change from another client redraws the board the same way.",
	"check the edge cases a human meets: an empty board, a note at the edge, two moves of the same note at once, and a reload in the middle of a change.",
	"leave the parts of the board other cards own as they are, and say in the pull request which function the next card builds on.",
	"run the whole test suite before the push and fix what breaks, since the invariant keeps every existing test green.",
}

// whiteboardBrief is card c's brief at the size a planner writes one: its
// intro, then numbered work lines over its directories, about 5 KB.
func whiteboardBrief(c whiteboardCard) string {
	var b strings.Builder
	b.WriteString(c.intro)
	for i := 1; b.Len() < 5000; i++ {
		fmt.Fprintf(&b, "\n\n%d. In %s, %s", i, c.dirs[i%len(c.dirs)], whiteboardSteps[i%len(whiteboardSteps)])
	}
	return b.String()
}

// whiteboard is a plan at the size of a live one: a spec of about 12 KB,
// 10 criteria of all four kinds and 8 cards of about 5 KB each, every
// test carried by the card whose directories hold its suite and the
// integration card citing each criterion once.
func whiteboard() (specPart, criteriaPart, []draftCard) {
	var glossary []string
	for _, c := range whiteboardCards {
		glossary = append(glossary, c.key+": "+c.summary+" "+c.why)
	}
	for _, term := range []string{"board", "note", "palette", "change", "client", "export"} {
		glossary = append(glossary, term+": one "+term+" of the whiteboard, as the server stores it and every client shows it to the human who works on the board.")
	}
	for _, c := range whiteboardCards {
		for i, step := range whiteboardSteps[:7] {
			glossary = append(glossary, fmt.Sprintf("%s rule %d: in %s, %s", c.key, i+1, c.dirs[i%len(c.dirs)], step))
		}
	}
	spec := specPart{Spec: answers.SpecBody{Outcome: "A shared whiteboard: a human opens a board in the browser, adds sticky notes in colors, moves them, " +
		"undoes a slip, sees the notes another human adds at once, and exports the board as an image. The server is one Go binary with its store; " +
		"the client is a web page it serves. Boards and notes survive a reload and a restart of the server.", Glossary: glossary, RulesOff: []string{}},
		Summary: "The foundation first, then the board API, the notes, the history, the sync, the export and the toolbar, then the acceptance tests."}
	test := func(id, promise, claim, inputs, expected, suite, name string) answers.Criterion {
		return answers.Criterion{ID: id, Kind: "test", Promise: promise, Claim: claim, Inputs: inputs, Expected: expected, Suite: suite, Name: name}
	}
	criteria := criteriaPart{Criteria: []answers.Criterion{
		test("board_crud", "A board's notes survive a reload.", "a board and its notes are stored", "POST a board and three notes, then GET the board", "the three notes with their text", "internal/board", "TestBoardSurvivesReload"),
		test("note_move", "A moved note stays where it was put.", "a move keeps the note's place", "move one of three notes twice", "the note at its last place, the others unmoved", "internal/board", "TestNoteMoveKeepsOrder"),
		test("sticky_colors", "Every color of the palette is kept.", "a note keeps its color", "one note per palette color", "each note read back with its color", "internal/notes", "TestStickyColorRoundTrip"),
		test("undo_depth", "Fifty changes can be taken back.", "undo walks back fifty changes", "fifty moves, then fifty undos", "the board as before the first move", "internal/history", "TestUndoFiftySteps"),
		test("live_sync", "Two humans see one board.", "a change reaches the other client", "two clients on one board, one adds a note", "the other client holds the note within a second", "internal/sync", "TestTwoClientsSeeOneBoard"),
		test("export_png", "A board exports as an image of its size.", "the export renders the board", "a board of three notes, 800 by 600", "a PNG of 800 by 600", "internal/export", "TestExportPNGSize"),
		{ID: "api_green", Kind: "invariant", Promise: "The server's tests stay green.", Suite: "./..."},
		{ID: "web_build", Kind: "invariant", Promise: "The web client still builds.", Suite: "web/..."},
		{ID: "toolbar_feel", Kind: "judgement", Promise: "The toolbar reads at a glance.", Claim: "every action has a labelled button", Inputs: "a screenshot of the toolbar", Prompt: "Does every button carry a label a human reads without a tooltip?"},
		{ID: "demo_ok", Kind: "human", Promise: "A human runs the demo board.", Claim: "the demo board works end to end", Evidence: "a recording of a session on the demo board"},
	}}
	var cards []draftCard
	for _, c := range whiteboardCards {
		var items []answers.Item
		for _, id := range c.cites {
			if c.role != "integration" {
				items = append(items, answers.Item{Criterion: id, Text: "The " + id + " promise holds on the built " + c.key + " work, as its test or check shows."})
			}
		}
		cards = append(cards, draftCard{Card: answers.Card{Key: c.key, Role: c.role, Rung: "cheap", Title: c.title, Why: c.why, Summary: c.summary,
			Directories: c.dirs, DependsOn: c.deps, Acceptance: items}, Brief: whiteboardBrief(c)})
	}
	return spec, criteria, cards
}

// whiteboardWorld is a world whose running plan t-plan holds the
// whiteboard's spec and criteria, its run at the cards step.
func whiteboardWorld(t *testing.T) *world {
	t.Helper()
	w := stagesStart(t, nil)
	spec, criteria, _ := whiteboard()
	for _, f := range []struct {
		step string
		part any
	}{{stagesStepSpec, spec}, {stagesStepCrit, criteria}} {
		if res, err := w.stagesFile(f.step, f.part); err != nil || len(res.Findings) > 0 {
			t.Fatalf("%s: %+v, %v", f.step, res, err)
		}
	}
	return w
}

// whiteboardReplan is whiteboardWorld whose eight cards filed as revision
// 1, with ana's replan of it pending: the run's path is the replan, and no
// card of the plan has a task yet.
func whiteboardReplan(t *testing.T) *world {
	t.Helper()
	w := whiteboardWorld(t)
	_, _, cards := whiteboard()
	for _, c := range cards {
		w.putCard(c)
	}
	if res, err := w.stagesFile(stagesStepCards, answers.CardsAnswer{}); err != nil || res.Revision != 1 {
		t.Fatalf("revision 1: %+v, %v", res, err)
	}
	if err := w.runner.Timeline().Append(context.Background(), "t-plan", stagesReplanStep,
		map[string]any{"origin": kernel.ReplanPerson, "by": "ana", "comment": "The export renders at twice the size.", "revision": 1}); err != nil {
		t.Fatal(err)
	}
	w.startRun("t-plan")
	return w
}

// putCard stores card c of t-plan as the planner does: its row, then its
// brief when it has one. A refusal of either fails the test.
func (w *world) putCard(c draftCard) {
	w.t.Helper()
	if res := w.draft(policy.ToolPutCard, c); len(res.Findings) > 0 {
		w.t.Fatalf("put %s: %q", c.Key, res.Findings)
	}
	if c.Brief == "" {
		return
	}
	if res := w.draft(policy.ToolWriteBrief, answers.BriefWrite{Key: c.Key, Text: c.Brief}); len(res.Findings) > 0 {
		w.t.Fatalf("the brief of %s: %q", c.Key, res.Findings)
	}
}

// draft calls the draft tool on t-plan with args, as the gateway hands
// the call over.
func (w *world) draft(tool string, args any) factoryd.AnswerFiled {
	w.t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		w.t.Fatal(err)
	}
	res, err := w.runner.FileAnswer(context.Background(), "t-plan", tool, raw)
	if err != nil {
		w.t.Fatalf("%s: %v", tool, err)
	}
	return res
}
