package console

import (
	"net/url"
	"slices"
	"strings"
	"testing"
)

// The view tools work the human's screen. The page's view and the call's words
// merge into one query that the view event carries after the tool's block.
// A word a menu does not carry is refused naming the menu's words.
func TestChatBoardView(t *testing.T) {
	r, _, g := newChatRig(t)
	ck, s := r.loggedIn(t)
	post := func(view, args string) []string {
		g.replies = [][]string{{fetchCall(0, "board_view", args)}, {say("done")}}
		_, ev, _ := chatPost(t, r, ck, s, chatPath, url.Values{"message": {"work the board"}, "view": {view}})
		return ev
	}
	// the page's view and the call's words merge; the routines control's
	// period rides along, and the event follows the tool's block
	ev := post("?project=ai-software-factory-code&q=cache&progress=oldest", `{"routines":"within","within":2,"unit":"hours"}`)
	at := slices.IndexFunc(ev, func(e string) bool {
		return strings.HasPrefix(e, "tool ") && strings.Contains(e, `"duration_ms":0,"name":"board_view"`)
	})
	if at < 0 {
		t.Fatalf("the turn holds no board_view tool block:\n%s", strings.Join(ev, "\n"))
	}
	if want := `view {"query":"?progress=oldest\u0026project=ai-software-factory-code\u0026q=cache\u0026routines=within\u0026unit=hours\u0026within=2"}`; ev[at+1] != want {
		t.Errorf("the view event does not follow the tool's block:\n%s", strings.Join(ev, "\n"))
	}
	// the stored answer names what the board now shows
	if !strings.Contains(ev[at], "routines within 2 hours") {
		t.Errorf("the tool's result does not say what the board shows:\n%s", strings.Join(ev, "\n"))
	}
	// routines within without its unit still names one: the control's own
	// defaults apply, as the page query's path gives them
	ev = post("?project=ai-software-factory-code", `{"routines":"within","within":2}`)
	at = slices.IndexFunc(ev, func(e string) bool {
		return strings.HasPrefix(e, "tool ") && strings.Contains(e, `"duration_ms":0,"name":"board_view"`)
	})
	if at < 0 || ev[at+1] != `view {"query":"?project=ai-software-factory-code\u0026routines=within\u0026unit=days\u0026within=2"}` {
		t.Errorf("routines within without a unit does not take days:\n%s", strings.Join(ev, "\n"))
	}
	if at >= 0 && !strings.Contains(ev[at], "routines within 2 days") {
		t.Errorf("the tool's result does not say the period whole:\n%s", strings.Join(ev, "\n"))
	}
	ev = post("?project=ai-software-factory-code", `{"routines":"within"}`)
	if !slices.Contains(ev, `view {"query":"?project=ai-software-factory-code\u0026routines=within\u0026unit=days\u0026within=1"}`) ||
		!slices.ContainsFunc(ev, func(e string) bool {
			return strings.HasPrefix(e, "tool ") && strings.Contains(e, "routines within 1 day")
		}) {
		t.Errorf("routines within without its period does not default to one day:\n%s", strings.Join(ev, "\n"))
	}
	// a find the call names with empty text clears; one it leaves out keeps
	ev = post("?project=ai-software-factory-code&q=cache", `{"find":""}`)
	if !slices.Contains(ev, `view {"query":"?project=ai-software-factory-code"}`) {
		t.Errorf("an emptied find does not clear the query:\n%s", strings.Join(ev, "\n"))
	}
	ev = post("?project=ai-software-factory-code&q=cache", `{"routines":"none"}`)
	if !slices.Contains(ev, `view {"query":"?project=ai-software-factory-code\u0026q=cache\u0026routines=none"}`) {
		t.Errorf("a call without find drops the page's:\n%s", strings.Join(ev, "\n"))
	}
	// newest and all name each menu's default
	ev = post("?project=ai-software-factory-code&queued=oldest&queued-only=blocked", `{"queued":"newest","queued_only":"all"}`)
	if !slices.Contains(ev, `view {"query":"?project=ai-software-factory-code"}`) {
		t.Errorf("newest and all do not name the default:\n%s", strings.Join(ev, "\n"))
	}
	// a plan's show rides as plan:n
	ev = post("?project=ai-software-factory-code", `{"queued_only":"plan:558"}`)
	if !slices.Contains(ev, `view {"query":"?project=ai-software-factory-code\u0026queued-only=plan%3A558"}`) {
		t.Errorf("plan:n does not ride along:\n%s", strings.Join(ev, "\n"))
	}
	// the card opens the drawer, its tab with it; the theme rides
	ev = post("?project=ai-software-factory-code", `{"card":"11","tab":"chat","theme":"light"}`)
	if !slices.Contains(ev, `view {"card":"ai-software-factory-code/11","query":"?project=ai-software-factory-code","tab":"chat","theme":"light"}`) {
		t.Errorf("the card, tab and theme do not ride along:\n%s", strings.Join(ev, "\n"))
	}
	// the POST's view field is bounded: one too long reads as absent (its
	// find with it), and a view word, the old wide view's too, drops
	ev = post("q="+strings.Repeat("a", chatViewMax+1), `{}`)
	if !slices.Contains(ev, `view {"query":"?project=ai-software-factory-code"}`) {
		t.Errorf("an overlong view field does not read as absent:\n%s", strings.Join(ev, "\n"))
	}
	ev = post("?project=ai-software-factory-code&view=wide&q=cache", `{}`)
	if !slices.Contains(ev, `view {"query":"?project=ai-software-factory-code\u0026q=cache"}`) {
		t.Errorf("a view word the board does not carry rides along:\n%s", strings.Join(ev, "\n"))
	}
	// reset clears every control and closes the drawer
	g.replies = [][]string{{fetchCall(0, "board_view_reset", `{}`)}, {say("done")}}
	_, ev, _ = chatPost(t, r, ck, s, chatPath, url.Values{"message": {"reset the view"},
		"view": {"?project=ai-software-factory-code&q=cache&routines=none&queued=oldest"}})
	if !slices.Contains(ev, `view {"card":"","query":"?project=ai-software-factory-code"}`) {
		t.Errorf("reset does not clear the view:\n%s", strings.Join(ev, "\n"))
	}
}
