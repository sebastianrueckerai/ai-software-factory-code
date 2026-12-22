package planning_test

import (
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
func (w *world) itemRows() []string { return w.kindRows(roundsStepCards, "card") }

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
	redirectsBare = "plan: card redirects: brief empty"
)

// A card is stored by its own call: a put with one field changes that
// field and keeps the others, the read gives the card back as put takes
// it, the list shows the rows and what the hand-in still lacks, and a
// drop names the cards that depended on it. Each stored put and drop is
// a row.
func TestADraftCardIsPutChangedReadListedAndDropped(t *testing.T) {
	w := cardsStepWorld(t, nil)
	wantText(t, "the foundation", w.draft(policy.ToolPutCard, roundsFoundation()),
		"stored card foundation (new). No findings on this card.\nThe hand-in still lacks 5 things: plan_list shows them.")
	wantText(t, "links-api", w.draft(policy.ToolPutCard, roundsCard("links-api", "feature", "links_crud")),
		"stored card links-api (new). No findings on this card.\nThe hand-in still lacks 3 things: plan_list shows them.")
	wantText(t, "links-api's dependencies", w.draft(policy.ToolPutCard, map[string]any{"key": "links-api", "depends_on": []string{"foundation"}}),
		"stored card links-api (changed: depends_on). No findings on this card.\nThe hand-in still lacks 3 things: plan_list shows them.")
	wantText(t, "the read", w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "card", ID: "links-api"}),
		"card links-api: drafted, 0 findings.\n```json\n{\n"+
			`  "key": "links-api",`+"\n"+
			`  "role": "feature",`+"\n"+
			`  "title": "Card links-api",`+"\n"+
			`  "why": "So the plan's feature gets built.",`+"\n"+
			`  "summary": "It builds the card's part of the plan. Its acceptance tests check it.",`+"\n"+
			`  "brief": "Build links-api.",`+"\n"+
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
			`  ]`+"\n"+
			"}\n```\n")
	redirects := roundsCard("redirects", "feature", "redirect_302", "links-api", "redirects")
	redirects.Brief = ""
	wantText(t, "redirects", w.draft(policy.ToolPutCard, redirects),
		"stored card redirects (new). 2 findings on this card:\n- "+redirectsSelf+"\n- "+redirectsBare+
			"\nPut redirects again with the fields that fix them.\nThe hand-in still lacks 3 things: plan_list shows them.")
	cards := "Cards: 3\n" +
		`  foundation  foundation  drafted  depends on -                     cites all_green     0 findings  "Card foundation"` + "\n" +
		`  links-api   feature     drafted  depends on foundation            cites links_crud    0 findings  "Card links-api"` + "\n" +
		`  redirects   feature     drafted  depends on links-api, redirects  cites redirect_302  2 findings  "Card redirects"` + "\n" +
		"The hand-in, filed with no outline, would refuse:\n  - " + redirectsSelf + "\n  - " + redirectsBare + "\n  - " + noIntegration
	wantText(t, "the list", w.draft(policy.ToolPlanList, answers.PlanList{}),
		"The plan draft.\nSpec: outcome set (66 characters), glossary 2, deploy no, rules off none, summary 74 characters. plan_read spec shows it whole.\nCriteria: 3\n"+
			`  links_crud    test       cited by links-api   0 findings  "A link made through the API is kept."`+"\n"+
			`  redirect_302  test       cited by redirects   0 findings  "A short link sends its visitor on."`+"\n"+
			`  all_green     invariant  cited by foundation  0 findings  "The existing tests stay green."`+"\n"+cards)
	wantText(t, "the cards' list", w.draft(policy.ToolPlanList, answers.PlanList{Of: "cards"}), cards)
	wantRefused(t, "a drop without a reason", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "card", ID: "links-api", Reason: " "}),
		"plan_drop: give a reason, one line: what makes links-api needless")
	wantRefused(t, "a drop of no card", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "card", ID: "nope", Reason: "Gone."}),
		"plan_drop: the draft holds no card nope. plan_list names the cards it holds")
	wantText(t, "the drop", w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "card", ID: "links-api", Reason: "Its work folds into redirects."}),
		"dropped card links-api. Cards whose depends_on names it: redirects.")
	wantRefused(t, "a read of the dropped card", w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "card", ID: "links-api"}),
		"plan_read: the draft holds no card links-api. plan_list names the cards it holds")
	if got, want := w.itemRows(), []string{"drop links-api 0", "put redirects 2", "put links-api 0", "put links-api 0", "put foundation 0"}; !slices.Equal(got, want) {
		t.Fatalf("rows %q, want %q", got, want)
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
			`plan_read: of "stage": give of spec, of criterion with a criterion's id or none, or of card with a card's key`},
		{"a list of the stages", policy.ToolPlanList, map[string]any{"of": "stages"},
			"plan_list: of names one list of the draft, criteria or cards, or none for the whole draft"},
		{"a drop of a criterion", policy.ToolPlanDrop, map[string]any{"of": "criterion", "id": "links_crud", "reason": "Not needed."},
			`plan_drop: of "criterion": the cards step drops no criteria. Give of card`},
		{"a put of a criterion", policy.ToolPutCriterion, map[string]any{"id": "links_crud", "promise": "A link is kept."},
			"put_criterion: the run is at its cards step: file it with file_cards"},
	} {
		wantRefused(t, c.name, w.draft(c.tool, c.args), c.want)
	}
	w.draft(policy.ToolPutCard, roundsFoundation())
	w.draft(policy.ToolPutCard, roundsCard("links-api", "feature", "links_crud"))
	wantRefused(t, "a third card", w.draft(policy.ToolPutCard, roundsCard("redirects", "feature", "redirect_302")),
		"put_card: the draft holds 2 cards, the bound of a round. Fold the work into a card it holds, or leave it to a later round")
	if got := w.draft(policy.ToolPutCard, map[string]any{"key": "links-api", "title": "Links of the shortener"}); !strings.HasPrefix(got.Text, "stored card links-api (changed: title). ") {
		t.Fatalf("a change at the bound: %+v", got)
	}
	if got, want := w.itemRows(), []string{"put links-api 0", "put links-api 0", "put foundation 0"}; !slices.Equal(got, want) {
		t.Fatalf("rows %q, want %q: a refusal stores nothing", got, want)
	}

	at := roundsStart(t, nil)
	wantRefused(t, "a put at the spec step", at.draft(policy.ToolPutCard, roundsFoundation()), "put_card: the run is at its spec step: file it with file_spec")
}

// A card whose brief the door refuses stores with the refusal on each of
// its first two tries, and on the third it stores without it, stamped
// unchecked, as a whole filing's last try does. A put that changes no
// field is no try: it stores nothing and writes no row.
func TestTheThirdRefusedBriefTryStoresTheCardUnchecked(t *testing.T) {
	w := cardsStepWorld(t, nil)
	c := roundsCard("links-api", "feature", "links_crud")
	c.Title = "Links for fooBar"
	const refusal = `plan: card links-api: The title names "fooBar". A title uses plain words. Move "fooBar" to the text.`
	const refused = " 1 finding on this card:\n- " + refusal + "\nPut links-api again with the fields that fix them.\nThe hand-in still lacks 5 things: plan_list shows them."
	wantText(t, "the first try", w.draft(policy.ToolPutCard, c), "stored card links-api (new)."+refused)
	for _, same := range []map[string]any{{"key": "links-api"}, {"key": "links-api", "title": c.Title, "role": "feature"}} {
		wantText(t, "a put of what the card holds", w.draft(policy.ToolPutCard, same), "card links-api is unchanged: it holds every field given."+refused)
	}
	wantText(t, "the second try", w.draft(policy.ToolPutCard, map[string]any{"key": "links-api", "summary": "It builds the links API. Its acceptance tests check it."}),
		"stored card links-api (changed: summary)."+refused)
	wantText(t, "the third try", w.draft(policy.ToolPutCard, map[string]any{"key": "links-api", "summary": "It serves the links API. Its acceptance tests check it."}),
		"stored card links-api (changed: summary). No findings on this card.\nThe hand-in still lacks 4 things: plan_list shows them.")
	if got := w.draft(policy.ToolPlanRead, answers.PlanRead{Of: "card", ID: "links-api"}); !strings.HasPrefix(got.Text, "card links-api: drafted, its brief filed unchecked, 0 findings.\n") {
		t.Fatalf("the read: %+v", got)
	}
	if got, want := w.itemRows(), []string{"put links-api 0", "put links-api 1", "put links-api 1"}; !slices.Equal(got, want) {
		t.Fatalf("rows %q, want %q: an unchanged put writes none", got, want)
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
		if len(res.Findings) > 0 || !strings.HasPrefix(res.Text, "stored card "+cards[i].Key+" (new). No findings on this card.\n") {
			t.Fatalf("card %s: %+v", cards[i].Key, res)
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
	if got := w.draft(policy.ToolPlanList, answers.PlanList{Of: "cards"}); !strings.HasSuffix(got.Text, "\nThe hand-in, filed with no outline, would pass.") {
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
	w := roundsStart(t, nil)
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
	if res, err := w.roundsFile(roundsStepSpec, roundsSpec()); err != nil || len(res.Findings) > 0 {
		t.Fatalf("spec: %+v, %v", res, err)
	}
	draw()
	since("the spec stored before the draw", false)
	res, err := w.roundsFile(roundsStepCrit, map[string]any{})
	if err != nil || !slices.Equal(res.Findings, []string{"plan: no criteria: the plan's integration card runs them, so give at least one"}) {
		t.Fatalf("a hand-in of no criteria: %+v, %v; want it refused", res, err)
	}
	wantRefusedRow(t, w, roundsStepCrit, res.Findings)
	since("a refused hand-in", false)
	if res, err := w.roundsFile(roundsStepCrit, roundsCriteria()); err != nil || len(res.Findings) > 0 {
		t.Fatalf("criteria: %+v, %v", res, err)
	}
	since("the criteria stored after the draw", true)
	draw()
	since("a new draw", false)
	w.draft(policy.ToolPutCard, roundsFoundation())
	w.draft(policy.ToolPutCard, roundsCard("links-api", "feature", "links_crud"))
	w.draft(policy.ToolPlanDrop, answers.PlanDrop{Of: "card", ID: "links-api", Reason: "Not needed."})
	since("two puts and a drop", true)
}

// The cards step's hand-in stores the revision a whole filing of the same
// cards stored: the whiteboard's eight cards, put one by one, file as
// round 1 of the plan with the spec and the criteria the earlier steps
// filed.
func TestTheHandInStoresTheWholePlanOfTheStoredCards(t *testing.T) {
	w := whiteboardWorld(t)
	spec, criteria, cards := whiteboard()
	for _, c := range cards {
		if res := w.draft(policy.ToolPutCard, c); len(res.Findings) > 0 {
			t.Fatalf("put %s: %q", c.Key, res.Findings)
		}
	}
	res, err := w.roundsFile(roundsStepCards, answers.CardsAnswer{})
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
	want.Round = 1
	for i := range want.Cards {
		want.Cards[i].Round = 1
	}
	got, _ := w.roundsStored(0)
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
	for _, c := range cards {
		if c.Key == "export" {
			c.Brief = ""
		}
		w.draft(policy.ToolPutCard, c)
	}
	res, err := w.roundsFile(roundsStepCards, answers.CardsAnswer{})
	if err != nil || !slices.Equal(res.Findings, []string{"plan: card export: brief empty"}) {
		t.Fatalf("hand-in: %+v, %v; want the export card's empty brief", res, err)
	}
	wantRefusedRow(t, w, roundsStepCards, res.Findings)
	if d, _, err := w.pg.PlanDraft(context.Background(), "t-plan"); err != nil || len(d.Items) != 1+10+8 {
		t.Fatalf("the draft after the refusal: %d items, %v; want the spec, the 10 criteria and the 8 cards", len(d.Items), err)
	}
	_, _, fixed := whiteboard()
	for _, c := range fixed {
		if c.Key == "export" {
			w.draft(policy.ToolPutCard, map[string]any{"key": "export", "brief": c.Brief})
		}
	}
	if res, err := w.roundsFile(roundsStepCards, answers.CardsAnswer{}); err != nil || len(res.Findings) > 0 || res.Revision != 1 {
		t.Fatalf("the hand-in after the fix: %+v, %v", res, err)
	}
}

// The hand-in holds the draft's row from its read to the stored
// revision: an edit that waits for the row runs on no draft once the
// revision is stored, and neither it nor a later one makes a new draft.
func TestADraftEditThatWaitsOnTheHandInIsRefusedAndMakesNoDraft(t *testing.T) {
	w := roundsStart(t, nil)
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
			w.draft(policy.ToolPutCard, c)
		}
		var wg sync.WaitGroup
		var put factoryd.AnswerFiled
		wg.Go(func() { put = w.draft(policy.ToolPutCard, map[string]any{"key": "export", "title": changed}) })
		wg.Go(func() {
			if res, err := w.roundsFile(roundsStepCards, answers.CardsAnswer{}); err != nil || res.Revision != 1 {
				t.Errorf("hand-in: %+v, %v", res, err)
			}
		})
		wg.Wait()
		p, _ := w.roundsStored(0)
		i := slices.IndexFunc(p.Cards, func(c plans.PlanCard) bool { return c.Key == "export" })
		refused := []string{"put_card: the plan is handed in as revision 1, this session's answer: a change to it is a replan. End the session"}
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
