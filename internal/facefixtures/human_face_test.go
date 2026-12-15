package facefixtures_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/facefixtures"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/schema/schematest"
)

// humanKinds are the 19 human card kinds of the census, by their fixtures,
// with the answers each face offers, from the plan's answer table: a work
// card's "I did it" and its way out where one can happen, and a template
// kind's own answers, which say what the factory saw. done is the effect
// of "I did it" and later the effect of "Not now", "" where the face has
// none.
var humanKinds = []struct {
	kind        string
	answers     []string
	template    bool
	done, later string
}{
	{"human issue", []string{"I did it", "Have the factory do it", "Not now"}, false, noCheck, stays},
	{"reproduction-rule card", []string{"I did it", "Not now"}, false, noCheck, stays},
	{"workflow-files card", []string{"I did it", "I cannot do this", "Not now"}, false,
		"The factory does not check this. The card closes, and the plan goes on.", stays + " The plan waits for it."},
	{"card moved to a human", []string{"I did it", "Not now"}, false, noCheck, stays},
	{"factory pull request on a project without agents", []string{"Merge it", "Reject and close it"}, true, "", ""},
	{"chat escalation", []string{"Move them to S3", "Not now"}, false, "", stays},
	{"alert (human)", []string{"Noted", "Not now"}, true, "", stays},
	{"alert that cleared (human)", []string{"Noted", "Not now"}, true, "", stays},
	{"chain stall", []string{"Run the chain again", "Look again", "End the card"}, true, "", ""},
	{"chain repair (human)", []string{"I did it", "Not now"}, true,
		"Closes the card and lets the red at commit 3c9a1e0 stand. A red chain at a newer head files a new card.", stays},
	{"roll refused", []string{"I did it", "Not now"}, true,
		"Closes the card. The factory judges the images of main's next green run again.", stays + " The new images stay off the cluster until they are signed."},
	{"roll failed", []string{"Try the roll again", "Not now", "End the card"}, true, "", stays + " Every card merged since the last roll waits for a green chain."},
	{"rerun", []string{"I did it", "Not now"}, true, mainRun, stays + " The merge queue stays paused until a push run of main is green."},
	{"still red", []string{"I did it", "Not now"}, true, mainRun, stays + " The merge queue stays paused until a push run of main is green."},
	{"config rejected", []string{"I did it", "Not now"}, true,
		"Closes the card. The factory checks each new commit of factory/, and a valid one takes effect within 30 seconds.", stays + " The configuration before it stays in force."},
	{"month cap", []string{"Noted", "Not now"}, true, "", stays + " Every model call waits until a human resets the month's count in the console's status panel, the limit is raised by a commit, or the month ends."},
	{"platform deaths", []string{"Noted", "Not now"}, true, "", stays},
	{"provider outage", []string{"Noted", "Not now"}, true, "", stays + " The asks that wait on the provider come to you through this card alone, and are judged when it answers again."},
	{"judgment budget", []string{"Add money to the chat", "Not now", "Noted"}, true, "", stays + " Every stopped card comes to you until the budget is raised or the month ends."},
	{"production held", []string{"Not now", "Deploy now", "Send back to the planner", "Take the plan off main"}, true, "",
		stays + " Production of code stays held while plan “empty commit fires gate” (#1947) is open on main."},
	{"routine for a human", []string{"I did it", "Have the factory do it", "Not now"}, false, noCheck, stays},
}

// The effects of the human cards' answers that many kinds share.
const (
	noCheck = "The factory does not check this. The card closes."
	stays   = "The card stays in Needs you."
	mainRun = "Closes the card. The factory reads main's next push run, and a green one ends the queue's pause."
)

// Requires a disposable Postgres (FACTORYD_TEST_DATABASE_URL). Every card that
// waits on a human holds a case from its filing. A card that asks at once is in
// Needs you with its case at the human, and each case's face offers 2 to 4 answers.
func TestEveryNeedsYouCardHoldsACase(t *testing.T) {
	ctx := context.Background()
	s, err := factoryd.OpenStore(ctx, schematest.DSN(t, "factoryd_human_face"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	type filed struct {
		name string
		card kernel.Task
		file func() error
	}
	var cards []filed
	parents := map[string]bool{}
	for _, k := range humanKinds {
		fx := fixtureOf(t, facefixtures.GroupCard, k.kind)
		if p := fx.Task.Parent; p != "" && !parents[p] {
			// the plan or the chat a card belongs to stands first
			parents[p] = true
			if err := s.CreateTask(ctx, kernel.Task{ID: p, Kind: "agent", Track: policy.TrackPlan, Status: "done", Repository: facefixtures.Repository, RiskClass: "standard", Objective: "Its parent"}); err != nil {
				t.Fatal(err)
			}
		}
		cards = append(cards, filed{k.kind, fx.Task, func() error {
			_, _, err := s.CreateHumanCard(ctx, fx.Task, *fx.Human)
			return err
		}})
	}
	bare := kernel.Task{ID: "t-0bare0", Kind: "human", Status: "waiting-human", Repository: facefixtures.Repository, IssueNumber: 3001,
		Source: kernel.SourceChat, RiskClass: "standard", Objective: "Should the nightly snapshots move to S3?"}
	cards = append(cards, filed{"a question with no answers of its own", bare, func() error {
		q := factoryd.HumanQuestion{Ask: "Should the nightly snapshots move to S3?", Why: "Only a human sets where the snapshots go."}
		_, _, err := s.CreateHumanCard(ctx, bare, factoryd.HumanAsk{Q: q, By: "sebastian", Asker: "agent", Via: kernel.ViaChat})
		return err
	}})
	info := fixtureOf(t, facefixtures.GroupCase, string(factoryd.CaseAgentRequestInfo))
	cards = append(cards, filed{"after request_info", info.Task, func() error {
		if err := s.CreateTask(ctx, info.Task); err != nil {
			return err
		}
		_, err := s.Record(ctx, kernel.Event{Repository: info.Task.Repository, TaskID: info.Task.ID, IssueNumber: info.Task.IssueNumber,
			Kind: kernel.EventQuestionAsked, Actor: kernel.FactoryDecider, Via: kernel.ViaFactoryd, Detail: info.Ask.Detail})
		return err
	}})
	for _, c := range cards {
		if err := c.file(); err != nil {
			t.Fatalf("%s: file it: %v", c.name, err)
		}
	}
	desk, err := s.CaseDesk(ctx, facefixtures.Repository)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cards {
		got, ok, err := s.Task(ctx, c.card.ID)
		want, at := "waiting-human", factoryd.CaseAtHuman
		switch {
		case c.card.Status == "waiting-poster":
			want = "waiting-poster"
		case c.card.Kind == "human" && factoryd.HumanCardStatus(c.card.Source) == "waiting-agent":
			// factoryd's own human card climbs first, out of Needs you
			want, at = "waiting-agent", factoryd.CaseOpen
		}
		if err != nil || !ok || got.Status != want {
			t.Errorf("%s: the card reads %s, %v, %v; want it %s", c.name, got.Status, ok, err, want)
			continue
		}
		i := slices.IndexFunc(desk.Cases, func(k factoryd.Case) bool { return k.TaskID == c.card.ID })
		if i < 0 || desk.Cases[i].Status != at {
			t.Errorf("%s: no %s case among %d live cases", c.name, at, len(desk.Cases))
			continue
		}
		if face := factoryd.CaseFace(desk.Cases[i], got, desk.Asks[desk.Cases[i].ID]); len(face.Offers) < 2 || len(face.Offers) > 4 {
			t.Errorf("%s: the case's face offers %+v, want 2 to 4 answers", c.name, face.Offers)
		}
	}
}
