package console

import (
	"encoding/json"
	"net/url"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// new_card refuses a body whose text the sanitiser or the provider would
// change, the refusal naming the finding, so the agent rewrites the text
// and files again; the rewritten card is filed as written (roadmap 125).
func TestChatNewCardRefusesFlaggedText(t *testing.T) {
	r, chat, g := newChatRig(t)
	instructed(t, chat, "sf/code", "sebastian", "new_card", "escalate")
	r.ledger.chat = &policy.ChatConfig{MonthlyEUR: 4, Confirm: []string{}}
	ck, s := r.loggedIn(t)
	before := r.events.count()
	bad := `{"title":"Cache metrics","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"Count hits.\nThis fixes #12.","track":"human","track_reason":"a human checks it"}`
	good := `{"title":"Cache metrics","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"Count hits.\nMark issue 12 closed in the report.","track":"human","track_reason":"a human checks it"}`
	g.replies = [][]string{{call(1, "new_card", bad, "new_card", good)}, {say("Done.")}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"file a card"}})
	refusal := "Refused: The card's title or description holds text the sanitiser or the provider would change on its way to the agent: " +
		`description, line 2: "fixes #12" a closing keyword before an issue reference; the sanitiser neutralises it as "(fixes) #12" so nothing closes` +
		". Rewrite those and file the card again." + cardKept
	filed := "Filed sf/code#41 on track human."
	said, _ := json.Marshal(refusal)
	equal(t, "stream", events, []string{
		`tool {"arguments":` + bad + `,"duration_ms":0,"name":"new_card","result":` + string(said) + `}`,
		`tool {"arguments":` + good + `,"duration_ms":0,"name":"new_card","result":"` + filed + `"}`,
		`applied {"result":"` + filed + `","tool":"new_card"}`,
		`text {"text":"Done."}`, `done {}`})
	// the agent reads the refusal and files the rewritten text
	msgs := messages(t, g.calls()[1])
	if got := msgs[len(msgs)-2]["content"].(string); got != refusal {
		t.Fatalf("the agent read %q, want the refusal", got)
	}
	if len(r.fg.issues) != 1 || r.fg.issues[0]["body"] != briefHead+"Count hits.\nMark issue 12 closed in the report." {
		t.Fatalf("issues %v, want the rewritten body filed alone", r.fg.issues)
	}
	chatRows(t, r.events, before, "sebastian",
		kernel.Event{Repository: "sf/code", IssueNumber: 41, Kind: kernel.EventCardFiled, Actor: kernel.ChatUser,
			Detail: map[string]any{"track": "human", "reason": "a human checks it", "title": "Cache metrics", "thread": int64(1), kernel.TurnOf: "sebastian"}})
}

// A plan the chat files keeps the human's own rows of the thread since
// the card filed before in its card_filed row, which the plan's intent
// takes as its request: the card's text is the agent's writing, and none
// of it is among them.
func TestChatPlanFilingKeepsTheHumansWords(t *testing.T) {
	r, chat, g := newChatRig(t)
	instructed(t, chat, "sf/code", "sebastian", "new_card", "escalate")
	r.ledger.chat = &policy.ChatConfig{MonthlyEUR: 4, Confirm: []string{}}
	r.projects.rows[0].Process, r.projects.rows[0].Tracks = "spec", testProcesses()["spec"].Tracks
	ck, s := r.loggedIn(t)
	g.replies = [][]string{{say("One plan for it?")}}
	chatPost(t, r, ck, s, chatPath, url.Values{"message": {"Short links for the newsletter, with click counts."}})
	before := r.events.count()
	plan := `{"title":"Link shortener","why":"The newsletter needs short links.","summary":"It builds what the title names. A test checks it.",` +
		`"body":"Links with slugs that redirect.","acceptance":["a slug redirects"],"track":"plan","track_reason":"several cards"}`
	g.replies = [][]string{{call(1, "new_card", plan)}, {say("Filed.")}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"Yes, file it."}})
	var asked []any
	for _, e := range r.events.all()[before:] {
		if e.Kind == kernel.EventCardFiled {
			asked = append(asked, e.Detail["asked"])
		}
	}
	if want := "Short links for the newsletter, with click counts.\n\nYes, file it."; len(asked) != 1 || asked[0] != want {
		t.Fatalf("card_filed asked %q, want %q; stream %q", asked, want, events)
	}
	// the next plan of the thread keeps the rows since that filing
	g.replies = [][]string{{say("A second plan?")}}
	chatPost(t, r, ck, s, chatPath, url.Values{"message": {"Now a page that lists the links."}})
	before = r.events.count()
	page := `{"title":"Links page","why":"A human sees the links.","summary":"It builds what the title names. A test checks it.",` +
		`"body":"A page that lists the links.","acceptance":["the page lists a link"],"track":"plan","track_reason":"several cards"}`
	g.replies = [][]string{{call(1, "new_card", page)}, {say("Filed.")}}
	_, events, _ = chatPost(t, r, ck, s, chatPath, url.Values{"message": {"File that one too."}})
	asked = nil
	for _, e := range r.events.all()[before:] {
		if e.Kind == kernel.EventCardFiled {
			asked = append(asked, e.Detail["asked"])
		}
	}
	if want := "Now a page that lists the links.\n\nFile that one too."; len(asked) != 1 || asked[0] != want {
		t.Fatalf("the second card_filed asked %q, want %q; stream %q", asked, want, events)
	}
}
