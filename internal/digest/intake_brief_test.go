package digest_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// An issue a human opens keeps its title as written. Its why line is the opening sentence of the body's first paragraph
// when that has at most 160 characters, and none for any other opening.
func TestAHumansIssueWhyIsItsOpeningSentence(t *testing.T) {
	long := strings.Repeat("word ", 33) + "ends here."
	for n, tc := range []struct{ title, body, why string }{
		{"board: cache drops on reload", "The board drops its cache on every reload. It costs a second a page.\n\nMore.", "The board drops its cache on every reload."},
		{"Board cache", "One line without a stop", "One line without a stop"},
		{"Board cache", "The board drops its cache\non every reload. It costs\na second a page.", "The board drops its cache on every reload."},
		{"Board cache", "The board drops its cache\r\non every reload.\r\n\r\nMore.", "The board drops its cache on every reload."},
		{"Board cache", "# Cache\n\nThe board drops its cache.", ""},
		{"Board cache", "### Cache\n\nThe board drops its cache.", ""},
		{"Board cache", "#12 is back after the reload. It costs a second.", "#12 is back after the reload."},
		{"Board cache", "- drops the cache\n- costs a second", ""},
		{"Board cache", "1. reload\n2. reload again", ""},
		{"Board cache", "> the cache is gone\n\nIt drops.", ""},
		{"Board cache", "```\npanic: cache\n```", ""},
		{"Board cache", long + " Then more.", ""},
		{"Board cache", "", ""},
	} {
		t.Run(fmt.Sprintf("body %d", n), func(t *testing.T) {
			i := briefNewIntake(t)
			for range 11 { // the board holds a card #12 for the body that names it
				i.fj.AddIssue("sf/app", "sebastian", "An earlier card", "It was filed before.")
			}
			if code, _ := i.open("sebastian", tc.title, tc.body); code != http.StatusOK {
				t.Fatalf("status = %d", code)
			}
			task := i.briefOnlyTask()
			if factoryd.CardTitle(task) != tc.title || task.Why != tc.why || task.Summary != "" || task.Objective != factoryd.IssueObjective(tc.title, strings.ReplaceAll(tc.body, "\r\n", "\n")) || task.BriefUnchecked {
				t.Errorf("issue %q: title %q, why %q, summary %q, objective %q, unchecked %v; want the why %q",
					tc.body, factoryd.CardTitle(task), task.Why, task.Summary, task.Objective, task.BriefUnchecked, tc.why)
			}
		})
	}
}

// Each shape of a human's brief files through its issue's mirror to the stored card. A summary without a why line stays,
// and a missing why line is the text's opening sentence.
func TestAHumansBriefOfEveryShapeIsStoredThroughItsMirror(t *testing.T) {
	const text = "The cache drops entries on reload. It must keep them."
	for _, c := range []struct {
		name         string
		b            factoryd.BriefText
		why, summary string
	}{
		{"why and summary", factoryd.BriefText{Why: "So the board loads.", Summary: "It caches. A test reads it.", Body: text}, "So the board loads.", "It caches. A test reads it."},
		{"why alone", factoryd.BriefText{Why: "So the board loads.", Body: text}, "So the board loads.", ""},
		{"summary alone", factoryd.BriefText{Summary: "It caches. A test reads it.", Body: text}, "The cache drops entries on reload.", "It caches. A test reads it."},
		{"text alone", factoryd.BriefText{Body: text}, "The cache drops entries on reload.", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			i := briefNewIntake(t)
			if code, _ := i.open("sebastian", "Keep the cache", factoryd.IssueText(c.b)); code != http.StatusOK {
				t.Fatalf("status = %d", code)
			}
			if task := i.briefOnlyTask(); task.Why != c.why || task.Summary != c.summary || task.Objective != "Keep the cache\n\n"+text {
				t.Errorf("brief %+v: stored why %q, summary %q, objective %q; want %q, %q and the text", c.b, task.Why, task.Summary, task.Objective, c.why, c.summary)
			}
		})
	}
}

// briefChatFiling is the console's card_filed row of a chat filing of issue n for the human sebastian, which the door filed
// unchecked or not.
func briefChatFiling(n int64, unchecked bool) kernel.Event {
	detail := map[string]any{"title": briefTitle2100, "track": "direct", "decider": "member"}
	if unchecked {
		detail["brief_unchecked"] = true
	}
	return kernel.Event{Repository: "sf/app", IssueNumber: n, Kind: factoryd.EventCardFiled, Actor: "sebastian", Via: factoryd.ViaChat, Detail: detail}
}

// A chat filing's card_filed row names the project agent as the writer of the card's text, whoever posted the issue. The
// intake stores the card as the agent's with the door's mark.
func TestAChatFilingsRowMarksTheStoredCardAsTheAgents(t *testing.T) {
	for _, poster := range []string{factoryd.ChatUser, "sebastian"} {
		for _, unchecked := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s unchecked %v", poster, unchecked), func(t *testing.T) {
				i := briefNewIntake(t)
				body := factoryd.IssueText(factoryd.BriefText{Why: briefLiveBrief.Why, Summary: briefLiveBrief.Summary, Body: "Narrow it."})
				n := i.fj.AddIssue("sf/app", poster, briefTitle2100, body, "agent").Number
				if _, err := i.pg.Record(t.Context(), briefChatFiling(n, unchecked)); err != nil {
					t.Fatal(err)
				}
				if code := i.deliver(n, poster, briefTitle2100, body); code != http.StatusOK {
					t.Fatalf("status = %d", code)
				}
				if task := i.briefOnlyTask(); task.BriefUnchecked != unchecked || !task.ChatFiled || task.Author != "sebastian" || task.Why != briefLiveBrief.Why ||
					task.Summary != briefLiveBrief.Summary || task.Objective != briefTitle2100+"\n\nNarrow it." || factoryd.BriefJobOf(task) != factoryd.BriefWork {
					t.Errorf("task = %+v, want the agent's card with the row's mark, its why line and summary", task)
				}
			})
		}
	}
}

// briefLateFilings answers its first FiledFor before the console's row: row, when set, records it right after.
type briefLateFilings struct {
	*factoryd.PGStore
	asked bool
	row   func()
}

func (f *briefLateFilings) FiledFor(ctx context.Context, repository string, issue int64) (factoryd.Filing, bool, error) {
	if f.asked {
		return f.PGStore.FiledFor(ctx, repository, issue)
	}
	f.asked = true
	if f.row != nil {
		defer f.row()
	}
	return factoryd.Filing{}, false, nil
}

// A human's confirm posts the agent's card under the human's account and the row lands after the post. The intake turns the
// card into the agent's whether the row lands during or after filing.
func TestAChatFilingsRowAfterItsIssueMarksTheCard(t *testing.T) {
	text := factoryd.IssueText(factoryd.BriefText{Summary: briefLiveBrief.Summary, Body: "Narrow it."})
	for _, during := range []bool{true, false} {
		t.Run(fmt.Sprintf("row during the intake %v", during), func(t *testing.T) {
			i := briefNewIntake(t)
			n := i.fj.AddIssue("sf/app", "sebastian", briefTitle2100, text, "agent").Number
			late := &briefLateFilings{PGStore: i.pg}
			i.in.Filings = late
			if during {
				late.row = func() {
					if _, err := i.pg.Record(t.Context(), briefChatFiling(n, false)); err != nil {
						t.Error(err)
					}
				}
			}
			if code := i.deliver(n, "sebastian", briefTitle2100, text); code != http.StatusOK {
				t.Fatalf("status = %d", code)
			}
			if !during {
				if task := i.briefOnlyTask(); task.ChatFiled || !task.BriefUnchecked || task.Why != "Narrow it." {
					t.Fatalf("before the row: task = %+v, want a human's card, marked unchecked, its why line the text's", task)
				}
				if _, err := i.pg.Record(t.Context(), briefChatFiling(n, false)); err != nil {
					t.Fatal(err)
				}
				if err := i.pg.MarkChatFiled(t.Context(), "sf/app", n, ""); err != nil {
					t.Fatal(err)
				}
			}
			if task := i.briefOnlyTask(); !task.ChatFiled || task.BriefUnchecked || task.Why != "" || task.Summary != briefLiveBrief.Summary || factoryd.BriefJobOf(task) != factoryd.BriefWork {
				t.Errorf("task = %+v, want the agent's card, checked as the door filed it, with no why line", task)
			}
		})
	}
}
