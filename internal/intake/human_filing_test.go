package intake_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forge"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/forgetest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// filingAsk is the ask of a chat's human card.
var filingAsk = factoryd.HumanAsk{Q: factoryd.HumanQuestion{Ask: "Config?", Why: "w", Info: "i"}, By: writer, Asker: "agent", Via: kernel.ViaChat}

// filingChatCard files the chat's human card id titled title, which asks at
// once, on the code repository of store.
func filingChatCard(r *rig, store interface {
	CreateHumanCard(ctx context.Context, t kernel.Task, ask factoryd.HumanAsk) (kernel.Task, bool, error)
	TaskByIssue(ctx context.Context, repository string, issueNumber int64) (kernel.Task, bool, error)
}, id, title string) (kernel.Task, forge.IssueRef, error) {
	return factoryd.FileHumanCard(context.Background(), store, r.f, filingRepo, factoryd.BriefText{Title: title, Body: "body"}, []string{"human"},
		kernel.Task{ID: id, Source: kernel.SourceChat}, filingAsk)
}

// filingNoAgents makes the code project one agents do not work on.
func filingNoAgents(r *rig) {
	none := seedProject(codeRepo)
	none.Agents = policy.AgentsNone
	r.setPolicy(treeOf(directTracks, map[string]policy.ProjectConfig{codeProject: none}))
}

// filingTouched are the paths of the requests to issue n of the code
// repository or below it: its labels, comments, state and the rest.
func filingTouched(fj *forgetest.Forgejo, n int64) []string {
	var out []string
	for _, q := range fj.Requests() {
		if strings.Contains(q.Path+"/", fmt.Sprintf("/repos/%s/issues/%d/", codeRepo, n)) {
			out = append(out, q.Path)
		}
	}
	return out
}

// A human card's row and its ask row land in one transaction. The webhook
// intake's failed one answers an error, so Forgejo delivers it again, and
// leaves neither row; the person's issue is not written to before the card
// exists. The redelivery files the card whole and mirrors its state.
func TestTheWebhookFilesNoHumanCardWhenItsTransactionFails(t *testing.T) {
	r := newRig(t, "filing")
	filingNoAgents(r)
	r.fj.AddIssue(codeRepo, writer, "Decide the colour", "red or blue", "human")
	lift := filingRefuse(t, r.pg, "INSERT", "events", "NEW.kind = 'question_asked'")
	payload := issuePayload("opened", 1, writer, "Decide the colour", "red or blue", "human")
	if rr := r.post("issues", payload); rr.Code == 200 {
		t.Fatalf("the failed delivery answered %d, want an error so Forgejo delivers it again", rr.Code)
	}
	if tasks, asks := filingCount(t, r.pg, `SELECT count(*) FROM tasks`), filingCount(t, r.pg, `SELECT count(*) FROM events WHERE kind = 'question_asked'`); tasks != 0 || asks != 0 {
		t.Fatalf("%d card rows and %d ask rows stand after a failed transaction, want none", tasks, asks)
	}
	if touched := filingTouched(r.fj, 1); len(touched) != 0 {
		t.Fatalf("the person's issue was touched: %q", touched)
	}
	lift()
	if rr := r.post("issues", payload); rr.Code != 200 {
		t.Fatalf("the redelivery answered %d: %s", rr.Code, rr.Body)
	}
	card, ok, err := r.pg.TaskByIssue(context.Background(), codeRepo, 1)
	if err != nil || !ok || card.Kind != "human" || card.Status != "waiting-agent" || filingCount(t, r.pg, `SELECT count(*) FROM tasks`) != 1 ||
		filingEvents(t, r.pg, card.ID, kernel.EventQuestionAsked) != 1 {
		t.Fatalf("card %+v (%v, %v), want one waiting-agent human card on #1 with its one ask", card, ok, err)
	}
	if touched := filingTouched(r.fj, 1); !slices.Contains(touched, "/api/v1/repos/"+codeRepo+"/issues/1/labels") {
		t.Fatalf("requests to the issue after the redelivery %q, want its state labels", touched)
	}
}

// Forgejo's search matches words in the title and the body, so only the
// bot's issue of exactly the title is taken on: a longer or a shorter title
// and another poster's issue of the title are not, and a new issue is filed.
func TestTheStrandedIssueIsTheBotsIssueOfTheExactTitleOnly(t *testing.T) {
	r := newRig(t, "filing")
	bot := r.fj.BotUser
	type issue struct{ title, body, poster string }
	for _, tc := range []struct {
		name, title string
		issues      []issue
		take        int // index into issues of the one taken on, -1 for a new issue
	}{
		{"the exact title by the bot among the others", "config",
			[]issue{{"config rejected", "", bot}, {"config", "", "someone"}, {"config", "", bot}, {"con", "config", bot}}, 2},
		{"a longer title", "longer", []issue{{"longer rejected", "", bot}}, -1},
		{"a shorter title", "shorter", []issue{{"short", "shorter", bot}}, -1},
		{"another poster", "poster", []issue{{"poster", "", "someone"}}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var numbers []int64
			for _, is := range tc.issues {
				numbers = append(numbers, r.fj.AddIssue(codeRepo, is.poster, is.title, is.body).Number)
			}
			want := int64(filingIssues(r.fj) + 1)
			if tc.take >= 0 {
				want = numbers[tc.take]
			}
			card, ref, err := filingChatCard(r, r.pg, "t-"+strings.ReplaceAll(tc.name, " ", "-"), tc.title)
			if err != nil || card.IssueNumber != want || ref.Number != want {
				t.Fatalf("card on #%d, ref #%d (%v); want #%d", card.IssueNumber, ref.Number, err, want)
			}
		})
	}
}
