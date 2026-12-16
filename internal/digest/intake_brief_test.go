package digest_test

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
)

// briefChatFiling is the console's card_filed row of a chat filing of issue n for the human sebastian, which the door filed
// unchecked or not.
func briefChatFiling(n int64, unchecked bool) kernel.Event {
	detail := map[string]any{"title": briefTitle2100, "track": "direct", "decider": "member"}
	if unchecked {
		detail["brief_unchecked"] = true
	}
	return kernel.Event{Repository: "sf/app", IssueNumber: n, Kind: kernel.EventCardFiled, Actor: "sebastian", Via: kernel.ViaChat, Detail: detail}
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
	text := brief.IssueText(brief.Text{Summary: briefLiveBrief.Summary, Body: "Narrow it."})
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
			if task := i.briefOnlyTask(); !task.ChatFiled || task.BriefUnchecked || task.Why != "" || task.Summary != briefLiveBrief.Summary || brief.JobOf(task) != brief.Work {
				t.Errorf("task = %+v, want the agent's card, checked as the door filed it, with no why line", task)
			}
		})
	}
}
