package console

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// A closed intake stops exactly the roadmap pull. A wake turn's new_card that carries a
// roadmap item answers the refusal, and no issue or filing is recorded.
func TestClosedIntakeRefusesTheRoadmapPullsFilings(t *testing.T) {
	r, chat, g := newChatRig(t)
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", Autonomy: policy.AutonomyAssisted, MergeRule: policy.MergeHuman}}
	ck, s := r.loggedIn(t)
	if rec := r.do(post("/projects/ai-software-factory-code/intake", url.Values{"csrf": {s.csrf}, "intake": {"closed"}}), ck); rec.Code != http.StatusNoContent {
		t.Fatalf("the intake switch's POST = %d: %s", rec.Code, rec.Body.String())
	}
	before := len(r.events.all())
	g.replies = [][]string{{call(1, "new_card", `{"title":"Build roadmap 276","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","track":"direct","track_reason":"the pull","roadmap_item":276}`)}, {call(2, "new_card", `{"title":"Build roadmap 276","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","track":"direct","track_reason":"the pull","roadmap_item":276}`)}, {say("Your intake is closed, so the roadmap was not pulled. Tell me what to file.")}}
	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, "queue_refill",
		"The queue of ai-software-factory-code is below 6: read docs/roadmap.md of the project's doc repository, then end.", nil); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	refused := "Refused: The intake of ai-software-factory-code is closed: the roadmap is not pulled. Tell the human what needs filing. An ask or a need still files."
	rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 10)
	if err != nil {
		t.Fatal(err)
	}
	refusedRow := false
	for _, row := range rows {
		for _, tc := range row.ToolCalls {
			if tc.Name == "new_card" {
				refusedRow = tc.Result == refused
			}
		}
	}
	if !refusedRow {
		t.Errorf("the pull's new_card was not refused with\n%s\namong %+v", refused, rows)
	}
	if len(r.fg.issues) != 0 {
		t.Errorf("the pull filed %v", r.fg.issues)
	}
	for _, e := range r.events.all()[before:] {
		if e.Kind == kernel.EventCardFiled {
			t.Errorf("the pull's filing was recorded: %+v", e)
		}
	}
}

// A closed intake takes every filing but the pull. A wake turn's reactive new_card with no
// roadmap item files and records while the switch is closed.
func TestAClosedIntakeStillTakesAReactiveWakesFiling(t *testing.T) {
	r, chat, g := newChatRig(t)
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", Autonomy: policy.AutonomyAssisted, MergeRule: policy.MergeHuman}}
	ck, s := r.loggedIn(t)
	if rec := r.do(post("/projects/ai-software-factory-code/intake", url.Values{"csrf": {s.csrf}, "intake": {"closed"}}), ck); rec.Code != http.StatusNoContent {
		t.Fatalf("the intake switch's POST = %d: %s", rec.Code, rec.Body.String())
	}
	before := len(r.events.all())
	g.replies = [][]string{{call(1, "new_card", `{"title":"Fix the flux","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"Count hits.\n\nAcceptance:\n- The metrics work","track":"direct","track_reason":"the timer's ask"}`)}, {call(2, "new_card", `{"title":"Fix the flux","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"Count hits.\n\nAcceptance:\n- The metrics work","track":"direct","track_reason":"the timer's ask"}`)}, {say("Filed it.")}}
	conv, err := chat.EnsureInbox(t.Context(), "sf/code", "sebastian")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.c.StartWake(t.Context(), "ai-software-factory-code", "sebastian", conv, "wake_timer", "Timer: the build broke.", nil); err != nil {
		t.Fatalf("StartWake: %v", err)
	}
	rows, err := chat.ChatMessages(t.Context(), "sf/code", "sebastian", conv, 10)
	if err != nil {
		t.Fatal(err)
	}
	filed := false
	for _, row := range rows {
		for _, tc := range row.ToolCalls {
			if tc.Name == "new_card" {
				filed = strings.Contains(tc.Result, "Filed sf/code#41 on track direct.")
			}
		}
	}
	if !filed {
		t.Errorf("the reactive wake's new_card did not file: %+v", rows)
	}
	if len(r.fg.issues) != 1 || strings.Contains(fmt.Sprint(r.fg.issues[0]["body"]), "Roadmap:") {
		t.Errorf("the reactive wake's issue = %+v, want one without a Roadmap line", r.fg.issues)
	}
	filedRow := false
	for _, e := range r.events.all()[before:] {
		if e.Kind == kernel.EventCardFiled {
			filedRow = true
		}
	}
	if !filedRow {
		t.Errorf("the reactive wake's filing was not recorded")
	}
}

// The member's explicit ask still files and starts on a closed intake:
// their own turn's new_card lands on track direct, ready to start.
func TestMembersAskStillFilesAndStartsOnAClosedIntake(t *testing.T) {
	r, chat, g := newChatRig(t)
	instructed(t, chat, "sf/code", "sebastian", "new_card", "escalate")
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", Autonomy: policy.AutonomyAssisted, MergeRule: policy.MergeHuman}}
	ck, s := r.loggedIn(t)
	if rec := r.do(post("/projects/ai-software-factory-code/intake", url.Values{"csrf": {s.csrf}, "intake": {"closed"}}), ck); rec.Code != http.StatusNoContent {
		t.Fatalf("the intake switch's POST = %d: %s", rec.Code, rec.Body.String())
	}
	before := len(r.events.all())
	g.replies = [][]string{{call(1, "new_card", `{"title":"Fix the flux","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"Count hits.\n\nAcceptance:\n- The metrics work","track":"direct","track_reason":"one fix","rung":"frontier","rung_reason":"touches the queue"}`)}, {say("Filed it for you.")}}
	code, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"the flux broke; file a direct card for it"}})
	equal(t, "code", code, 200)
	if !strings.Contains(events[1], `"result":"Filed sf/code#41 on track direct."`) {
		t.Errorf("the member's new_card did not file on track direct: %v", events)
	}
	equal(t, "the issue's body", r.fg.issues[0]["body"], briefHead+"Count hits.\n\nAcceptance:\n- The metrics work\n\n```card\nrung: frontier\nrung_reason: touches the queue\n```")
	rows := r.events.all()[before:]
	if len(rows) != 1 || rows[0].Kind != kernel.EventCardFiled || rows[0].IssueNumber != 41 || rows[0].Detail["track"] != "direct" {
		t.Errorf("the member's filing recorded %+v, want one card_filed row of #41 on track direct", rows)
	}
}

// A roadmap item one card already builds is refused naming the card, before any issue is
// posted. An item no card cites files.
func TestNewCardRefusesATakenRoadmapItem(t *testing.T) {
	r, chat, g := newChatRig(t)
	instructed(t, chat, "sf/code", "sebastian", "new_card", "escalate")
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", Autonomy: policy.AutonomyAssisted, MergeRule: policy.MergeHuman}}
	r.tasks.roadmap = map[string]kernel.Task{"sf/code 276": {ID: "t-holder", Status: "running", IssueNumber: 12}}
	ck, s := r.loggedIn(t)
	g.replies = [][]string{{call(1, "new_card", `{"title":"Build roadmap 276","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"The plan's item.\n\nAcceptance:\n- The pull files it","track":"direct","track_reason":"the pull","roadmap_item":276}`)}, {say("It is taken.")}}
	code, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"file roadmap item 276"}})
	equal(t, "code", code, 200)
	if !strings.Contains(events[0], "\"result\":\"Refused: Card t-holder (#12, running) already builds roadmap item 276. Wait for it to end, or close it and file again with `refile_of` 12."+cardKept+"\"") {
		t.Errorf("the taken item's new_card = %v", events)
	}
	if len(r.fg.issues) != 0 {
		t.Fatalf("the taken item filed %v", r.fg.issues)
	}
	// an item no card cites files, its issue carrying the Roadmap line
	g.replies = [][]string{{call(1, "new_card", `{"title":"Build roadmap 312","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"The plan's item.\n\nAcceptance:\n- The pull files it","track":"direct","track_reason":"the pull","roadmap_item":312}`)}, {say("Filed it.")}}
	code, events, _ = chatPost(t, r, ck, s, chatPath, url.Values{"message": {"file roadmap item 312"}})
	equal(t, "code", code, 200)
	if !strings.Contains(events[1], `"result":"Filed sf/code#41 on track direct."`) {
		t.Errorf("the free item's new_card = %v", events)
	}
	equal(t, "the issue's body", r.fg.issues[0]["body"], briefHead+"The plan's item.\n\nAcceptance:\n- The pull files it\n\n```card\nroadmap_item: 312\n```")
	rows := r.events.all()
	last := rows[len(rows)-1]
	if last.Kind != kernel.EventCardFiled || last.IssueNumber != 41 || last.Detail["roadmap_item"] != 312 {
		t.Errorf("the pull's filing recorded %+v, want a card_filed row of #41 with roadmap_item 312", last)
	}
}

// new_card's refile_of writes the "Refile of #N" line beside the Roadmap
// line, and needs the item it frees.
func TestNewCardRefileOf(t *testing.T) {
	r, chat, g := newChatRig(t)
	instructed(t, chat, "sf/code", "sebastian", "new_card", "escalate")
	r.ledger.files = map[string]policy.ProjectConfig{"ai-software-factory-code": {Repository: "sf/code", Autonomy: policy.AutonomyAssisted, MergeRule: policy.MergeHuman}}
	ck, s := r.loggedIn(t)
	g.replies = [][]string{{call(1, "new_card", `{"title":"Refile 66","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"The plan again.\n\nAcceptance:\n- The pull files it","track":"direct","track_reason":"the pull","refile_of":1547}`)}, {say("Refused.")}}
	_, events, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"refile"}})
	if !strings.Contains(events[0], "`refile_of` frees a roadmap item, and the card names none") || len(r.fg.issues) != 0 {
		t.Errorf("refile_of alone = %v, issues %v", events, r.fg.issues)
	}
	g.replies = [][]string{{call(1, "new_card", `{"title":"Refile 66","why":"The board needs it.","summary":"It builds what the title names. A test checks it.","body":"The plan again.\n\nAcceptance:\n- The pull files it","track":"direct","track_reason":"the pull","roadmap_item":66,"refile_of":1547}`)}, {say("Filed.")}}
	chatPost(t, r, ck, s, chatPath, url.Values{"message": {"refile 66"}})
	equal(t, "the issue's body", r.fg.issues[0]["body"], briefHead+"The plan again.\n\nAcceptance:\n- The pull files it\n\n```card\nroadmap_item: 66\nrefile_of: 1547\n```")
}
