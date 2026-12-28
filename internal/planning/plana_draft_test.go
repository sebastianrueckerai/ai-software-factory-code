package planning_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/plans"
)

// itemRows are t-plan's plan_item rows of the cards step, newest first,
// as "op id findings".
func (w *world) itemRows() []string { return w.kindRows(stagesStepCards, "card") }

// kindRows are t-plan's plan_item rows of step on items of kind, every
// kind for "", newest first, as "op id findings".
func (w *world) kindRows(step, kind string) []string {
	w.t.Helper()
	rows, err := w.pg.TaskEventsOfKind(context.Background(), "t-plan", kernel.EventPlanItem, 50)
	if err != nil {
		w.t.Fatal(err)
	}
	var out []string
	for _, e := range rows {
		if e.Detail["step"] == step && (kind == "" || e.Detail["kind"] == kind) {
			out = append(out, fmt.Sprintf("%v %v %v", e.Detail["op"], e.Detail["id"], e.Detail["findings"]))
		}
	}
	return out
}

func wantText(t *testing.T, what string, got factoryd.AnswerFiled, want string) {
	t.Helper()
	if len(got.Findings) > 0 || got.Text != want {
		t.Fatalf("%s:\n%q, refused %q\nwant\n%q", what, got.Text, got.Findings, want)
	}
}

func wantRefused(t *testing.T, what string, got factoryd.AnswerFiled, want string) {
	t.Helper()
	if !slices.Equal(got.Findings, []string{want}) || got.Text != "" {
		t.Fatalf("%s: refused %q, text %q\nwant refused %q", what, got.Findings, got.Text, want)
	}
}

// wantRefusedRow fails t unless t-plan's plan_refused rows are one, of
// step with findings.
func wantRefusedRow(t *testing.T, w *world, step string, findings []string) {
	t.Helper()
	rows, err := w.pg.TaskEventsOfKind(context.Background(), "t-plan", kernel.EventPlanRefused, 5)
	if err != nil || len(rows) != 1 || rows[0].Detail["step"] != step || fmt.Sprint(rows[0].Detail["findings"]) != fmt.Sprint(findings) {
		t.Fatalf("plan_refused rows %+v, %v; want one of step %s with %q", rows, err, step, findings)
	}
}

const (
	noIntegration = "plan: 0 cards with role integration; the process wants exactly one"
	redirectsSelf = "plan: card redirects: depends on itself"
	redirectsBare = "plan: card redirects has no brief: write it"
)

// A card put with no rung gets a finding at its put that names the two
// rungs and the class each starts on; a put that names one clears it.
func TestACardPutWithNoRungIsToldToNameOne(t *testing.T) {
	w := cardsStepWorld(t, nil)
	c := stagesFoundation()
	c.Rung = ""
	const want = "write_brief stores it. 1 finding on this card:\n- plan: card foundation: no rung, the model the card starts on: cheap starts it on small, for routine, well-specified work; " +
		"frontier starts it on big, for hard work. Name it with put_card, and give rung_reason, one line on why\nPut foundation again with the fields that fix them.\n"
	if res := w.draft(policy.ToolPutCard, c); len(res.Findings) > 0 || !strings.Contains(res.Text, want) {
		t.Fatalf("the put with no rung: %+v, want the text to hold %q", res, want)
	}
	res := w.draft(policy.ToolPutCard, map[string]any{"key": "foundation", "rung": "frontier", "rung_reason": "the contract every card builds on"})
	if len(res.Findings) > 0 || !strings.Contains(res.Text, "No findings on this card.") {
		t.Fatalf("the put that names the rung: %+v", res)
	}
}

// A card's row and its brief are stored by their own calls: a row stores
// with no brief and says it lacks one, a put with one field changes that
// field and keeps the others, the read gives the row back as put takes
// it with the brief after it, the list shows the rows with each brief's
// state and what the filing still lacks, and a drop names the cards
// that depended on it and takes the brief with the row. Each stored put
// and drop is a row.
func TestADraftCardIsPutChangedReadListedAndDropped(t *testing.T) {
	w := cardsStepWorld(t, nil)
	const missing = " Its brief is missing: write_brief stores it."
	wantText(t, "the foundation's row", w.draft(policy.ToolPutCard, stagesFoundation()),
		"stored card foundation (new)."+missing+" No findings on this card.\nThe filing still lacks 6 things: plan_list shows them.")
	wantText(t, "the foundation's brief", w.draft(policy.ToolWriteBrief, answers.BriefWrite{Key: "foundation", Text: "Build foundation."}),
		"stored the brief of card foundation (new). No findings on this brief.\nThe filing still lacks 5 things: plan_list shows them.")
	wantText(t, "links-api's row", w.draft(policy.ToolPutCard, stagesCard("links-api", "feature", "links_crud")),
		"stored card links-api (new)."+missing+" No findings on this card.\nThe filing still lacks 4 things: plan_list shows them.")
	wantText(t, "links-api's brief", w.draft(policy.ToolWriteBrief, answers.BriefWrite{Key: "links-api", Text: "Build links-api."}),
		"stored the brief of card links-api (new). No findings on this brief.\nThe filing still lacks 3 things: plan_list shows them.")
	wantText(t, "links-api's dependencies", w.draft(policy.ToolPutCard, map[string]any{"key": "links-api", "depends_on": []string{"foundation"}}),
		"stored card links-api (changed: depends_on). No findings on this card.\nThe filing still lacks 3 things: plan_list shows them.")
	wantText(t, "the read", w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "card", ID: "links-api"}),
		"card links-api: drafted, 0 findings on its row.\n```json\n{\n"+
			`  "key": "links-api",`+"\n"+
			`  "role": "feature",`+"\n"+
			`  "title": "Card links-api",`+"\n"+
			`  "why": "So the plan's feature gets built.",`+"\n"+
			`  "summary": "It builds the card's part of the plan. Its acceptance tests check it.",`+"\n"+
			`  "directories": [`+"\n"+
			`    "internal/links"`+"\n"+
			`  ],`+"\n"+
			`  "depends_on": [`+"\n"+
			`    "foundation"`+"\n"+
			`  ],`+"\n"+
			`  "acceptance": [`+"\n"+
			`    {`+"\n"+
			`      "criterion": "links_crud",`+"\n"+
			`      "text": "TestOflinks-api in internal/links: it works"`+"\n"+
			`    }`+"\n"+
			`  ],`+"\n"+
			`  "rung": "cheap"`+"\n"+
			"}\n```\n"+
			"Its brief, 16 characters, 0 findings, between the two marker lines:\n----- brief -----\nBuild links-api.\n----- brief -----\n")
	wantText(t, "redirects' row", w.draft(policy.ToolPutCard, stagesCard("redirects", "feature", "redirect_302", "links-api", "redirects")),
		"stored card redirects (new)."+missing+" 1 finding on this card:\n- "+redirectsSelf+
			"\nPut redirects again with the fields that fix them.\nThe filing still lacks 3 things: plan_list shows them.")
	cards := "Cards: 3\n" +
		`  foundation  foundation  drafted  depends on -                     cites all_green     0 findings  brief stored   "Card foundation"` + "\n" +
		`  links-api   feature     drafted  depends on foundation            cites links_crud    0 findings  brief stored   "Card links-api"` + "\n" +
		`  redirects   feature     drafted  depends on links-api, redirects  cites redirect_302  1 finding   brief missing  "Card redirects"` + "\n" +
		"The filing would refuse:\n  - " + redirectsSelf + "\n  - " + redirectsBare + "\n  - " + noIntegration
	wantText(t, "the list", w.draft(policy.ToolPlanList, answers.PlanList{}),
		"The plan draft.\nSpec: outcome set (66 characters), glossary 2, deploy no, rules off none, summary 74 characters. plan_read spec shows it whole.\nCriteria: 3\n"+
			`  links_crud    test       cited by links-api   0 findings  "A link made through the API is kept."`+"\n"+
			`  redirect_302  test       cited by redirects   0 findings  "A short link sends its visitor on."`+"\n"+
			`  all_green     invariant  cited by foundation  0 findings  "The existing tests stay green."`+"\n"+cards)
	wantText(t, "the cards' list", w.draft(policy.ToolPlanList, answers.PlanList{Of: "cards"}), cards)
	wantRefused(t, "a drop without a reason", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "card", ID: "links-api", Reason: " "}),
		"plan_drop: the reason is empty, longer than 300 characters or more than one line: give one line on what makes links-api needless")
	wantRefused(t, "a drop of no card", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "card", ID: "nope", Reason: "Gone."}),
		"plan_drop: the draft holds no card nope. plan_list names the cards it holds")
	wantText(t, "the drop", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "card", ID: "links-api", Reason: "Its work folds into redirects."}),
		"dropped card links-api. Cards whose depends_on names it: redirects.")
	wantRefused(t, "a read of the dropped card", w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "card", ID: "links-api"}),
		"plan_read: the draft holds no card links-api. plan_list names the cards it holds")
	wantRefused(t, "a brief of the dropped card", w.draft(policy.ToolWriteBrief, answers.BriefWrite{Key: "links-api", Text: "Build links-api."}),
		"write_brief: the draft holds no card links-api. put_card stores its row first, or plan_list names the cards it holds")
	if got, want := w.itemRows(), []string{"drop links-api 0", "put redirects 1", "put links-api 0", "put links-api 0", "put foundation 0"}; !slices.Equal(got, want) {
		t.Fatalf("rows %q, want %q", got, want)
	}
	if got, want := w.kindRows(stagesStepCards, "brief"), []string{"put links-api 0", "put foundation 0"}; !slices.Equal(got, want) {
		t.Fatalf("brief rows %q, want %q", got, want)
	}
	d, _, err := w.pg.PlanDraft(context.Background(), "t-plan")
	if err != nil || slices.ContainsFunc(d.Items, func(it factoryd.DraftItem) bool { return it.ID == "links-api" }) {
		t.Fatalf("the draft after the drop: %+v, %v; want no item of links-api", d.Items, err)
	}
	drop, err := w.pg.TaskEventsOfKind(context.Background(), "t-plan", kernel.EventPlanItem, 1)
	if err != nil || drop[0].Detail["reason"] != "Its work folds into redirects." {
		t.Fatalf("the drop's row %v, %v: want its reason", drop, err)
	}
}

// A call that cannot be addressed, or a new card past the round's bound,
// stores nothing and says what to do; a draft tool off the run's step is
// refused with the step's tool.
func TestADraftToolRefusesWhatItCannotStore(t *testing.T) {
	w := cardsStepWorld(t, func(w *world) {
		w.shape(policy.PlanShape{MaxCards: 2, MinCards: 1, Foundation: true, Integration: true})
	})
	for _, c := range []struct {
		name string
		tool string
		args any
		want string
	}{
		{"an unknown field", policy.ToolPutCard, map[string]any{"key": "links-api", "cards": []string{}},
			`put_card: the arguments do not decode: json: unknown field "cards". Give the fields by put_card's schema`},
		{"a field of another type", policy.ToolPutCard, map[string]any{"key": "links-api", "directories": "internal/links"},
			"put_card: the arguments do not decode: json: cannot unmarshal string into Go struct field Card.directories of type []string. Give the fields by put_card's schema"},
		{"a capital in the key", policy.ToolPutCard, map[string]any{"key": "Links"},
			`put_card: key "Links": lowercase letters, digits and dashes, 2 to 32. Choose another key`},
		{"no key", policy.ToolPutCard, map[string]any{"title": "Links"},
			`put_card: key "": lowercase letters, digits and dashes, 2 to 32. Choose another key`},
		{"a read of a stage", policy.ToolPlanRead, map[string]any{"of": "stage", "id": "core"},
			"plan_read: the draft holds no stage core. plan_list names the stages it holds"},
		{"a drop of a criterion", policy.ToolPlanDrop, map[string]any{"of": "criterion", "id": "links_crud", "reason": "Not needed."},
			`plan_drop: of "criterion": the cards step drops no criteria. Give of card`},
		{"a put of a criterion", policy.ToolPutCriterion, map[string]any{"id": "links_crud", "promise": "A link is kept."},
			"put_criterion: the run is at its cards step, which this tool does not serve: use that step's tools, and file with file_cards"},
	} {
		wantRefused(t, c.name, w.draft(c.tool, c.args), c.want)
	}
	w.draft(policy.ToolPutCard, stagesFoundation())
	w.draft(policy.ToolPutCard, stagesCard("links-api", "feature", "links_crud"))
	wantRefused(t, "a third card", w.draft(policy.ToolPutCard, stagesCard("redirects", "feature", "redirect_302")),
		"put_card: the plan holds 2 cards, its bound. Drop a card that has not started with plan_drop, or put the work into a card that the draft holds.")
	if got := w.draft(policy.ToolPutCard, map[string]any{"key": "links-api", "title": "Links of the shortener"}); !strings.HasPrefix(got.Text, "stored card links-api (changed: title). ") {
		t.Fatalf("a change at the bound: %+v", got)
	}
	wantRefused(t, "an edit of no brief", w.draft(policy.ToolEditBrief, answers.BriefEdit{Key: "links-api", Old: "Build", New: "Make"}),
		"edit_brief: card links-api has no brief yet. write_brief stores it whole")
	wantRefused(t, "a brief of no card", w.draft(policy.ToolWriteBrief, answers.BriefWrite{Key: "redirects", Text: "Build redirects."}),
		"write_brief: the draft holds no card redirects. put_card stores its row first, or plan_list names the cards it holds")
	wantRefused(t, "a brief with a field of the row", w.draft(policy.ToolWriteBrief, map[string]any{"key": "links-api", "text": "Build links-api.", "title": "Links"}),
		`write_brief: the arguments do not decode: json: unknown field "title". Give the fields by write_brief's schema`)
	wantRefused(t, "a row with a brief", w.draft(policy.ToolPutCard, map[string]any{"key": "links-api", "brief": "Build links-api."}),
		`put_card: the arguments do not decode: json: unknown field "brief". Give the fields by put_card's schema`)
	if got, want := w.itemRows(), []string{"put links-api 0", "put links-api 0", "put foundation 0"}; !slices.Equal(got, want) {
		t.Fatalf("rows %q, want %q: a refusal stores nothing", got, want)
	}
	if got := w.kindRows(stagesStepCards, "brief"); len(got) != 0 {
		t.Fatalf("brief rows %q, want none: a refusal stores nothing", got)
	}

	at := stagesStart(t, nil)
	wantRefused(t, "a put at the spec step", at.draft(policy.ToolPutCard, stagesFoundation()), "put_card: the run is at its spec step, which this tool does not serve: use that step's tools, and file with file_spec")
	wantRefused(t, "a brief at the spec step", at.draft(policy.ToolWriteBrief, answers.BriefWrite{Key: "foundation", Text: "Build foundation."}),
		"write_brief: the run is at its spec step, which this tool does not serve: use that step's tools, and file with file_spec")
	if got := at.draft(policy.ToolFileCards, map[string]any{}); !got.Gated || !slices.Equal(got.Findings, []string{"file_cards: the run is at its spec step, which this tool does not serve: use that step's tools, and file with file_spec"}) {
		t.Fatalf("a filing at the spec step: %+v, want it refused at the gate", got)
	}
	if got := at.draft(policy.ToolFileSpec, map[string]any{}); got.Gated || len(got.Findings) == 0 {
		t.Fatalf("a filing of an empty spec: %+v, want its content refused past the gate", got)
	}
}

// A card whose row's text the door refuses stores with the refusal on
// each of its first two puts, and on the third it stores without it,
// stamped unchecked, as a whole filing's last try does; its brief counts
// its own tries at its own door the same way, an edit as a try. A put or
// a brief that changes nothing is no try: it stores nothing and writes
// no row.
func TestTheThirdRefusedTryStoresTheRowOrTheBriefUnchecked(t *testing.T) {
	w := cardsStepWorld(t, nil)
	c := stagesCard("links-api", "feature", "links_crud")
	c.Title = "Links for fooBar"
	const refusal = `plan: card links-api: The title names "fooBar". A title uses plain words. Move "fooBar" to the text.`
	const missing = " Its brief is missing: write_brief stores it."
	refused := func(lacks int) string {
		return fmt.Sprintf(" 1 finding on this card:\n- %s\nPut links-api again with the fields that fix them.\nThe filing still lacks %d things: plan_list shows them.", refusal, lacks)
	}
	wantText(t, "the row's first try", w.draft(policy.ToolPutCard, c), "stored card links-api (new)."+missing+refused(6))
	for _, same := range []map[string]any{{"key": "links-api"}, {"key": "links-api", "title": c.Title, "role": "feature"}} {
		wantText(t, "a put of what the card holds", w.draft(policy.ToolPutCard, same), "card links-api is unchanged: it holds every field given."+missing+refused(6))
	}
	const lineRefusal = `plan: card links-api: The text names "due.go:88". Lines move with a merge. Name the function or the type, or quote a value in backticks.`
	briefRefused := "1 finding on this brief:\n- " + lineRefusal + "\nReplace the passages that fix them with edit_brief, or write it again.\nThe filing still lacks 6 things: plan_list shows them."
	wantText(t, "the brief's first try", w.draft(policy.ToolWriteBrief, answers.BriefWrite{Key: "links-api", Text: "Build links-api as due.go:88 does."}),
		"stored the brief of card links-api (new). "+briefRefused)
	wantText(t, "a brief of what the card holds", w.draft(policy.ToolWriteBrief, answers.BriefWrite{Key: "links-api", Text: "Build links-api as due.go:88 does."}),
		"the brief of card links-api is unchanged: it holds that text. "+briefRefused)
	wantText(t, "the brief's second try", w.draft(policy.ToolEditBrief, answers.BriefEdit{Key: "links-api", Old: "Build", New: "Make"}),
		"stored the brief of card links-api (changed: one passage, 4 characters in place of 5). "+briefRefused)
	wantText(t, "the row's second try", w.draft(policy.ToolPutCard, map[string]any{"key": "links-api", "summary": "It builds the links API. Its acceptance tests check it."}),
		"stored card links-api (changed: summary)."+refused(6))
	wantText(t, "the row's third try", w.draft(policy.ToolPutCard, map[string]any{"key": "links-api", "summary": "It serves the links API. Its acceptance tests check it."}),
		"stored card links-api (changed: summary). No findings on this card.\nThe filing still lacks 5 things: plan_list shows them.")
	if got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "card", ID: "links-api"}); !strings.HasPrefix(got.Text, "card links-api: drafted, filed unchecked, 0 findings on its row.\n") ||
		!strings.Contains(got.Text, "Its brief, 33 characters, 1 finding, between the two marker lines:\n----- brief -----\nMake links-api as due.go:88 does.\n----- brief -----\n") {
		t.Fatalf("the read after the row's third try: %+v", got)
	}
	wantText(t, "the brief's third try", w.draft(policy.ToolEditBrief, answers.BriefEdit{Key: "links-api", Old: "Make", New: "Serve"}),
		"stored the brief of card links-api (changed: one passage, 5 characters in place of 4). No findings on this brief.\nThe filing still lacks 4 things: plan_list shows them.")
	if got := w.draft(policy.ToolPlanList, answers.PlanList{Of: "cards"}); !strings.Contains(got.Text, "0 findings  brief stored, unchecked") {
		t.Fatalf("the list after the brief's third try:\n%s", got.Text)
	}
	if got, want := w.itemRows(), []string{"put links-api 0", "put links-api 1", "put links-api 1"}; !slices.Equal(got, want) {
		t.Fatalf("rows %q, want %q: an unchanged put writes none", got, want)
	}
	if got, want := w.kindRows(stagesStepCards, "brief"), []string{"put links-api 0", "put links-api 1", "put links-api 1"}; !slices.Equal(got, want) {
		t.Fatalf("brief rows %q, want %q: an unchanged brief writes none", got, want)
	}
}

// opencode runs tool calls in parallel: eight cards put at once are eight
// cards, and two puts of one card at once keep both fields. The
// whiteboard's eight cards make a plan the hand-in takes.
func TestPutsInParallelLoseNothing(t *testing.T) {
	w := whiteboardWorld(t)
	_, _, cards := whiteboard()
	var wg sync.WaitGroup
	results := make([]factoryd.AnswerFiled, len(cards))
	for i, c := range cards {
		wg.Go(func() { results[i] = w.draft(policy.ToolPutCard, c) })
	}
	wg.Wait()
	for i, res := range results {
		if len(res.Findings) > 0 || !strings.HasPrefix(res.Text, "stored card "+cards[i].Key+" (new). Its brief is missing: write_brief stores it. No findings on this card.\n") {
			t.Fatalf("card %s: %+v", cards[i].Key, res)
		}
	}
	for i, c := range cards {
		wg.Go(func() { results[i] = w.draft(policy.ToolWriteBrief, answers.BriefWrite{Key: c.Key, Text: c.Brief}) })
	}
	wg.Wait()
	for i, res := range results {
		if len(res.Findings) > 0 || !strings.HasPrefix(res.Text, "stored the brief of card "+cards[i].Key+" (new). No findings on this brief.\n") {
			t.Fatalf("the brief of %s: %+v", cards[i].Key, res)
		}
	}
	d, _, err := w.pg.PlanDraft(context.Background(), "t-plan")
	if err != nil {
		t.Fatal(err)
	}
	var places []int
	for _, it := range d.Items {
		if it.Kind == "card" {
			places = append(places, it.Pos)
		}
	}
	if slices.Sort(places); !slices.Equal(places, []int{1, 2, 3, 4, 5, 6, 7, 8}) {
		t.Fatalf("places %v, want one card each in 1 to 8", places)
	}
	if got := w.draft(policy.ToolPlanList, answers.PlanList{Of: "cards"}); !strings.HasSuffix(got.Text, "\nThe filing would pass.") {
		t.Fatalf("the list of the whiteboard:\n%s", got.Text)
	}
	wg.Go(func() {
		w.draft(policy.ToolPutCard, map[string]any{"key": "export", "title": "Export of a board as a picture"})
	})
	wg.Go(func() {
		w.draft(policy.ToolPutCard, map[string]any{"key": "export", "summary": "It renders a board to a PNG. A test checks its size."})
	})
	wg.Wait()
	got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "card", ID: "export"}).Text
	for _, want := range []string{`"title": "Export of a board as a picture"`, `"summary": "It renders a board to a PNG. A test checks its size."`, `"depends_on": [`} {
		if !strings.Contains(got, want) {
			t.Fatalf("export after two puts at once lacks %s:\n%s", want, got)
		}
	}
	if n := len(w.itemRows()); n != 10 {
		t.Fatalf("%d rows, want 10", n)
	}
}

// The draw guard reads a planner's progress from the card's event rows, as
// the ladder reads them: a stored part and a stored or dropped draft item
// after the draw are what the draw bought, a refused hand-in is not.
func TestTheDrawGuardReadsStoredPartsAndItemsFromTheRows(t *testing.T) {
	w := stagesStart(t, nil)
	ctx := context.Background()
	facts := func() cases.CaseFacts {
		events, err := w.pg.TaskEvents(ctx, "t-plan", carddigest.CardDigestEvents)
		if err != nil {
			t.Fatal(err)
		}
		var f cases.CaseFacts
		f.EventFacts(events)
		if f.LastDrawAt == nil {
			t.Fatal("no draw read")
		}
		return f
	}
	draw := func() {
		if _, err := w.pg.Record(ctx, kernel.Event{Repository: repo, TaskID: "t-plan", IssueNumber: 1, Kind: kernel.EventCardExtended, Actor: "alice", Via: kernel.ViaFactoryd,
			Detail: map[string]any{"pool": true, "sessions": 1, "head": "", "checks": "", "from_sessions": 0}}); err != nil {
			t.Fatal(err)
		}
	}
	since := func(what string, revised bool) {
		t.Helper()
		if f := facts(); f.RevisedSinceDraw != revised {
			t.Fatalf("%s: revised %v; want %v", what, f.RevisedSinceDraw, revised)
		}
	}
	if res, err := w.stagesFile(stagesStepSpec, stagesSpec()); err != nil || len(res.Findings) > 0 {
		t.Fatalf("spec: %+v, %v", res, err)
	}
	draw()
	since("the spec stored before the draw", false)
	res, err := w.stagesFile(stagesStepCrit, map[string]any{})
	if err != nil || !slices.Equal(res.Findings, []string{"plan: no criteria: the plan's integration card runs them, so give at least one"}) {
		t.Fatalf("a hand-in of no criteria: %+v, %v; want it refused", res, err)
	}
	wantRefusedRow(t, w, stagesStepCrit, res.Findings)
	since("a refused hand-in", false)
	if res, err := w.stagesFile(stagesStepCrit, stagesCriteria()); err != nil || len(res.Findings) > 0 {
		t.Fatalf("criteria: %+v, %v", res, err)
	}
	since("the criteria stored after the draw", true)
	draw()
	since("a new draw", false)
	w.putCard(stagesFoundation())
	w.putCard(stagesCard("links-api", "feature", "links_crud"))
	w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "card", ID: "links-api", Reason: "Not needed."})
	since("two cards and a drop", true)
}

// The cards step's hand-in stores the revision a whole filing of the same
// cards stored: the whiteboard's eight cards, put one by one, file as the
// plan's one stage with the spec and the criteria the earlier steps filed,
// and the integration card holds the items factoryd writes, one per
// criterion.
func TestTheHandInStoresTheWholePlanOfTheStoredCards(t *testing.T) {
	w := whiteboardWorld(t)
	spec, criteria, cards := whiteboard()
	for _, c := range cards {
		w.putCard(c)
	}
	res, err := w.stagesFile(stagesStepCards, answers.CardsAnswer{})
	if err != nil || len(res.Findings) > 0 || res.Revision != 1 {
		t.Fatalf("hand-in: %+v, %v", res, err)
	}
	whole, err := json.Marshal(map[string]any{"summary": spec.Summary, "criteria": criteria.Criteria, "cards": cards})
	if err != nil {
		t.Fatal(err)
	}
	var want plans.Plan
	if err := json.Unmarshal(whole, &want); err != nil {
		t.Fatal(err)
	}
	want.Spec = &plans.Spec{Outcome: spec.Spec.Outcome, Glossary: spec.Spec.Glossary, RulesOff: []string{}}
	for i := range want.Cards {
		want.Cards[i].Brief = cards[i].Brief
		if want.Cards[i].Role == "integration" {
			want.Cards[i].Acceptance = factorydItems(criteria.Criteria)
		}
	}
	got, _ := w.stagesStored(0)
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(want)
	if string(gb) != string(wb) {
		t.Fatalf("revision 1:\n%s\nwant\n%s", gb, wb)
	}
	if d, ok, err := w.pg.PlanDraft(context.Background(), "t-plan"); err != nil || ok {
		t.Fatalf("the draft after the hand-in: %+v, %v, %v; want it gone", d, ok, err)
	}
}

// A refused hand-in names the card by key, keeps the draft as it is and
// is a row; a put that fixes the card lets the next hand-in through.
func TestARefusedHandInNamesTheCardAndKeepsTheDraft(t *testing.T) {
	w := whiteboardWorld(t)
	_, _, cards := whiteboard()
	var export string
	for _, c := range cards {
		if c.Key == "export" {
			export, c.Brief = c.Brief, ""
		}
		w.putCard(c)
	}
	if got := w.draft(policy.ToolPlanList, answers.PlanList{Of: "cards"}); !strings.Contains(got.Text, "brief missing") || !strings.HasSuffix(got.Text, "would refuse:\n  - plan: card export has no brief: write it") {
		t.Fatalf("the list before the hand-in:\n%s", got.Text)
	}
	res, err := w.stagesFile(stagesStepCards, answers.CardsAnswer{})
	if err != nil || !slices.Equal(res.Findings, []string{"plan: card export has no brief: write it"}) {
		t.Fatalf("hand-in: %+v, %v; want the export card's missing brief", res, err)
	}
	wantRefusedRow(t, w, stagesStepCards, res.Findings)
	if d, _, err := w.pg.PlanDraft(context.Background(), "t-plan"); err != nil || len(d.Items) != 1+10+8+7 {
		t.Fatalf("the draft after the refusal: %d items, %v; want the spec, the 10 criteria, the 8 rows and 7 briefs", len(d.Items), err)
	}
	if res := w.draft(policy.ToolWriteBrief, answers.BriefWrite{Key: "export", Text: export}); len(res.Findings) > 0 {
		t.Fatalf("the export brief: %q", res.Findings)
	}
	if res, err := w.stagesFile(stagesStepCards, answers.CardsAnswer{}); err != nil || len(res.Findings) > 0 || res.Revision != 1 {
		t.Fatalf("the hand-in after the fix: %+v, %v", res, err)
	}
}

// The hand-in holds the draft's row from its read to the stored
// revision: an edit that waits for the row runs on no draft once the
// revision is stored, and neither it nor a later one makes a new draft.
func TestADraftEditThatWaitsOnTheHandInIsRefusedAndMakesNoDraft(t *testing.T) {
	w := stagesStart(t, nil)
	ctx := context.Background()
	reading, store, stored := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var n int
	var handErr error
	go func() {
		defer close(stored)
		n, handErr = w.pg.HandInPlanDraft(ctx, "t-plan", 0, func(factoryd.PlanDraft) (json.RawMessage, string, error) {
			close(reading)
			<-store
			return json.RawMessage(`{"cards": []}`), "sha-1", nil
		})
	}()
	<-reading
	edit := func() error {
		return w.pg.EditPlanDraft(ctx, "t-plan", 0, func(*factoryd.PlanDraft) (bool, error) {
			t.Error("the edit ran on a handed-in draft")
			return true, nil
		})
	}
	waited := make(chan error, 1)
	go func() { waited <- edit() }()
	select {
	case err := <-waited:
		t.Fatalf("the edit ended while the hand-in held the draft: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	close(store)
	<-stored
	if handErr != nil || n != 1 {
		t.Fatalf("the hand-in: revision %d, %v; want 1", n, handErr)
	}
	for what, err := range map[string]error{"the waiting edit": <-waited, "a later edit": edit()} {
		var h *factoryd.HandedIn
		if !errors.As(err, &h) || h.Revision != 1 {
			t.Fatalf("%s: %v; want revision 1 handed in", what, err)
		}
	}
	if d, ok, err := w.pg.PlanDraft(ctx, "t-plan"); err != nil || ok {
		t.Fatalf("the draft after the hand-in: %+v, %v, %v; want none", d, ok, err)
	}
}

// A put beside the hand-in either lands before the hand-in reads the
// draft, and the revision holds it, or is refused as handed in, and the
// revision holds the card as it was; no draft is left either way.
func TestAPutBesideTheHandInIsInTheRevisionOrRefused(t *testing.T) {
	const was, changed = "Export of a board as an image", "Export of a board as a PNG"
	for range 10 {
		w := whiteboardWorld(t)
		_, _, cards := whiteboard()
		for _, c := range cards {
			w.putCard(c)
		}
		var wg sync.WaitGroup
		var put factoryd.AnswerFiled
		wg.Go(func() { put = w.draft(policy.ToolPutCard, map[string]any{"key": "export", "title": changed}) })
		wg.Go(func() {
			if res, err := w.stagesFile(stagesStepCards, answers.CardsAnswer{}); err != nil || res.Revision != 1 {
				t.Errorf("hand-in: %+v, %v", res, err)
			}
		})
		wg.Wait()
		p, _ := w.stagesStored(0)
		i := slices.IndexFunc(p.Cards, func(c plans.PlanCard) bool { return c.Key == "export" })
		refused := []string{"put_card: the plan is filed as revision 1, this session's answer: a change to it is a replan. End the session"}
		switch {
		case strings.HasPrefix(put.Text, "stored card export (changed: title). ") && p.Cards[i].Title == changed:
		case slices.Equal(put.Findings, refused) && p.Cards[i].Title == was:
		default:
			t.Fatalf("put %+v beside a revision whose export is titled %q", put, p.Cards[i].Title)
		}
		if d, ok, err := w.pg.PlanDraft(context.Background(), "t-plan"); err != nil || ok {
			t.Fatalf("the draft after the hand-in: %+v, %v, %v; want none", d, ok, err)
		}
	}
}

// edit_brief replaces one passage of a stored brief and nothing else: the
// brief after it is the brief before with that passage replaced, byte for
// byte, and every other item of the draft is as it was. A passage that
// matches twice, matches only with other spaces, matches nowhere or is
// empty stores nothing and says why.
func TestAnEditReplacesOnePassageOfABriefAndNothingElse(t *testing.T) {
	w := whiteboardWorld(t)
	_, _, cards := whiteboard()
	for _, c := range cards {
		w.putCard(c)
	}
	const brief = "Build the export: render the board's notes onto an image of the board's bounds.\n\n" +
		"1. In internal/export, draw each note at its place.\n" +
		"2. In internal/export, serve the image as a download.\n\n" +
		"Check the size: a board of 800 by 600 exports as a PNG of 800 by 600."
	wantText(t, "the brief", w.draft(policy.ToolWriteBrief, answers.BriefWrite{Key: "export", Text: brief}),
		"stored the brief of card export (changed: the whole text). No findings on this brief.\nThe filing would pass: file it with file_cards.")
	const read = "Copy the passage as plan_read card export shows it"
	for _, c := range []struct {
		name, old, want string
	}{
		{"a passage twice", "In internal/export, ", "edit_brief: the brief of card export holds old 2 times. Give more of the text around it, so it matches once"},
		{"a passage with other spaces", "draw each note  at its\nplace.", "edit_brief: the brief of card export holds old with other spaces or line breaks. " + read},
		{"a passage of no place", "draw every note", "edit_brief: the brief of card export holds no passage equal to old. " + read},
		{"no passage", "", "edit_brief: old is empty. Give the passage to replace as plan_read card export shows it"},
		{"the whole brief", brief, "edit_brief: the brief of card export would be empty. Keep some text, or write the brief again with write_brief"},
	} {
		wantRefused(t, c.name, w.draft(policy.ToolEditBrief, answers.BriefEdit{Key: "export", Old: c.old}), c.want)
	}
	before, _, err := w.pg.PlanDraft(context.Background(), "t-plan")
	if err != nil {
		t.Fatal(err)
	}
	rows := len(w.kindRows(stagesStepCards, "brief"))
	wantText(t, "the edit", w.draft(policy.ToolEditBrief, answers.BriefEdit{Key: "export", Old: "serve the image as a download.", New: "serve the image as a download named after the board."}),
		"stored the brief of card export (changed: one passage, 52 characters in place of 30). No findings on this brief.\nThe filing would pass: file it with file_cards.")
	after, _, err := w.pg.PlanDraft(context.Background(), "t-plan")
	if err != nil || len(after.Items) != len(before.Items) {
		t.Fatalf("the draft after the edit: %d items, %v; want %d", len(after.Items), err, len(before.Items))
	}
	const edited = "Build the export: render the board's notes onto an image of the board's bounds.\n\n" +
		"1. In internal/export, draw each note at its place.\n" +
		"2. In internal/export, serve the image as a download named after the board.\n\n" +
		"Check the size: a board of 800 by 600 exports as a PNG of 800 by 600."
	for i, it := range after.Items {
		was := before.Items[i]
		if it.Kind == "brief" && it.ID == "export" {
			var b struct{ Text string }
			if err := json.Unmarshal(it.Body, &b); err != nil || b.Text != edited {
				t.Fatalf("the export brief after the edit:\n%q, %v\nwant\n%q", b.Text, err, edited)
			}
			continue
		}
		if it.Kind != was.Kind || it.ID != was.ID || !bytes.Equal(it.Body, was.Body) || !slices.Equal(it.Findings, was.Findings) {
			t.Fatalf("item %d after the edit %s %s %s, was %s %s %s", i, it.Kind, it.ID, it.Body, was.Kind, was.ID, was.Body)
		}
	}
	if n := len(w.kindRows(stagesStepCards, "brief")); n != rows+1 {
		t.Fatalf("%d brief rows after the edit, want %d", n, rows+1)
	}
}

// A plan's draft goes with its task's end: a plan that ends done or
// closed takes it, the cascade its items; a failed plan, which is
// reopened to go on, keeps it until it closes.
func TestADraftGoesWhenItsPlanEndsDoneOrClosed(t *testing.T) {
	ctx := context.Background()
	held := func(w *world) bool {
		t.Helper()
		_, ok, err := w.pg.PlanDraft(ctx, "t-plan")
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	t.Run("done", func(t *testing.T) {
		w := cardsStepWorld(t, nil)
		if !held(w) {
			t.Fatal("no draft after the spec and the criteria")
		}
		if err := w.pg.TransitionTask(ctx, "t-plan", []string{"running"}, "done"); err != nil {
			t.Fatal(err)
		}
		if held(w) {
			t.Fatal("the draft outlived its plan's end done")
		}
	})
	t.Run("failed, then closed", func(t *testing.T) {
		w := cardsStepWorld(t, nil)
		if err := w.pg.TransitionTask(ctx, "t-plan", []string{"running"}, "failed"); err != nil {
			t.Fatal(err)
		}
		if !held(w) {
			t.Fatal("a failed plan lost its draft")
		}
		if err := w.pg.EndClosed(ctx, "t-plan", []string{"failed"}, "a human closed it"); err != nil {
			t.Fatal(err)
		}
		if held(w) {
			t.Fatal("the draft outlived its plan's end closed")
		}
	})
}

// factorydItems are the integration card's acceptance items factoryd
// writes for criteria: one per criterion, its claim, inputs, expected
// numbers, suite and test's name for a test, its suite for an invariant,
// its claim for a judgement or a human criterion, joined by ": ".
func factorydItems(criteria []answers.Criterion) []plans.PlanItem {
	var out []plans.PlanItem
	for _, c := range criteria {
		var text string
		switch c.Kind {
		case "test":
			var parts []string
			for _, f := range []string{c.Claim, c.Inputs, c.Expected, c.Suite, c.Name} {
				if f != "" {
					parts = append(parts, f)
				}
			}
			text = strings.Join(parts, ": ")
		case "invariant":
			text = c.Suite
		default:
			text = c.Claim
		}
		out = append(out, plans.PlanItem{Criterion: c.ID, Text: text})
	}
	return out
}
