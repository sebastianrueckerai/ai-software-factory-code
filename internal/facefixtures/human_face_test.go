package facefixtures_test

import (
	"context"
	"slices"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/facefixtures"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd/factorydtest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/casekinds"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// Every human card of the census, and a bare chat question, holds a case from its filing. A card that asks
// at once is in Needs you with its case at the human, and each case's face offers 2 to 4 answers.
func TestEveryNeedsYouCardHoldsACase(t *testing.T) {
	ctx := context.Background()
	s := factorydtest.Store(t, "facefixtures")
	type filed struct {
		name string
		card kernel.Task
		file func() error
	}
	var cards []filed
	parents := map[string]bool{}
	for _, fx := range facefixtures.All() {
		if fx.Group != facefixtures.GroupCard || fx.Human == nil {
			continue
		}
		if p := fx.Task.Parent; p != "" && !parents[p] {
			// the plan or the chat a card belongs to stands first
			parents[p] = true
			if err := s.CreateTask(ctx, kernel.Task{ID: p, Kind: "agent", Track: policy.TrackPlan, Status: "done", Repository: facefixtures.Repository, RiskClass: "standard", Objective: "Its parent"}); err != nil {
				t.Fatal(err)
			}
		}
		cards = append(cards, filed{fx.Kind, fx.Task, func() error {
			_, _, err := s.CreateHumanCard(ctx, fx.Task, *fx.Human)
			return err
		}})
	}
	bare := kernel.Task{ID: "t-0bare0", Kind: "human", Status: "waiting-human", Repository: facefixtures.Repository, IssueNumber: 3001,
		Source: kernel.SourceChat, RiskClass: "standard", Objective: "Should the nightly snapshots move to S3?"}
	cards = append(cards, filed{"a question with no answers of its own", bare, func() error {
		q := cases.HumanQuestion{Ask: "Should the nightly snapshots move to S3?", Why: "Only a human sets where the snapshots go."}
		_, _, err := s.CreateHumanCard(ctx, bare, cases.HumanAsk{Q: q, By: "sebastian", Asker: "agent", Via: kernel.ViaChat})
		return err
	}})
	info := fixture(t, facefixtures.GroupCase, string(casekinds.CaseAgentRequestInfo)).fx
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
		want, at := "waiting-human", cases.CaseAtHuman
		switch {
		case c.card.Status == "waiting-poster":
			want = "waiting-poster"
		case c.card.Kind == "human" && cases.HumanCardStatus(c.card.Source) == "waiting-agent":
			// factoryd's own human card climbs first, out of Needs you
			want, at = "waiting-agent", cases.CaseOpen
		}
		if err != nil || !ok || got.Status != want {
			t.Errorf("%s: the card reads %s, %v, %v; want it %s", c.name, got.Status, ok, err, want)
			continue
		}
		i := slices.IndexFunc(desk.Cases, func(k cases.Case) bool { return k.TaskID == c.card.ID })
		if i < 0 || desk.Cases[i].Status != at {
			t.Errorf("%s: no %s case among %d live cases", c.name, at, len(desk.Cases))
			continue
		}
		var offers []string
		for _, o := range factoryd.CaseFace(desk.Cases[i], got, desk.Asks[desk.Cases[i].ID]).Offers {
			offers = append(offers, o.Label)
		}
		if want := answersWrong(got.Source, desk.Cases[i], offers); want != "" {
			t.Errorf("%s: the case's face offers %q, want %s", c.name, offers, want)
		}
	}
}
