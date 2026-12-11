package digest_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// u6CarriesCheck fails t unless refusal carries every line CheckBrief writes for b as job, so the writer reads the door's own words.
func u6CarriesCheck(t *testing.T, refusal string, b factoryd.BriefText, job factoryd.BriefJob) {
	t.Helper()
	lines := factoryd.CheckBrief(b, job, u6BriefRefs{})
	if len(lines) == 0 {
		t.Fatalf("CheckBrief passes %+v", b)
	}
	for _, l := range lines {
		if !strings.Contains(refusal, l) {
			t.Errorf("the refusal %q lacks %q", refusal, l)
		}
	}
}

// u6DelegateDoor is a delegate hand-over of card t-parent whose tries count per parent; post sends the brief b.
func u6DelegateDoor(t *testing.T) (post func(b factoryd.BriefText) (int, http.Header, string), d *u6Delegation) {
	t.Helper()
	d = u6NewDelegation(t, nil)
	return func(b factoryd.BriefText) (int, http.Header, string) {
		body, _ := json.Marshal(map[string]any{"task_id": "t-parent", "title": b.Title, "why": b.Why, "summary": b.Summary,
			"brief": "In store.go add an index on the priority column; a test reads it.", "acceptance": []string{"TestPriorityIndex passes"}})
		rr := u6Serve(d.handler, http.MethodPost, "/internal/delegations", string(body))
		return rr.Code, rr.Header(), rr.Body.String()
	}, d
}

// Every filing door of the factory checks the brief its writer wrote. A bad brief comes back as the door's refusal with
// CheckBrief's words, and an accepted one files with its why line and summary stored.
func TestEveryFilingDoorChecksTheBrief(t *testing.T) {
	for _, door := range []struct {
		name string
		job  factoryd.BriefJob
		file func(t *testing.T, b factoryd.BriefText) (string, factoryd.Task)
	}{
		{"planner card", factoryd.BriefWork, func(t *testing.T, b factoryd.BriefText) (string, factoryd.Task) {
			return u6NewPlanner(t, nil).filePlanCard(b)
		}},
		{"delegate", factoryd.BriefWork, func(t *testing.T, b factoryd.BriefText) (string, factoryd.Task) {
			post, d := u6DelegateDoor(t)
			code, header, body := post(b)
			if code != http.StatusCreated {
				if header.Get(gateway.HeaderDecision) != gateway.RefusedBrief {
					t.Errorf("the refusal's decision = %q, want the door's", header.Get(gateway.HeaderDecision))
				}
				return body, factoryd.Task{}
			}
			child, _ := d.filed(code, body)
			return "", child
		}},
		{"chat escalate", factoryd.BriefAsk, func(t *testing.T, b factoryd.BriefText) (string, factoryd.Task) {
			g := bareDigest(t, 0)
			u6Maintenance(g)
			u6Repo(g)
			card, err := factoryd.EscalateToHuman(factoryd.WithBriefTry(t.Context(), 1), g.pg, g.f, factoryd.Repo{Owner: "sf", Name: "app"},
				factoryd.HumanQuestion{Ask: b.Title, Why: b.Why, Info: "i", Recommendation: "r", Choices: []factoryd.QuestionChoice{{Value: "a", Label: "a"}, {Value: "b", Label: "b"}}},
				"sebastian", factoryd.Task{Source: factoryd.SourceChat})
			var no *factoryd.BriefRefusal
			if errors.As(err, &no) {
				return no.Error(), factoryd.Task{}
			}
			if err != nil {
				t.Fatal(err)
			}
			return "", card
		}},
		{"agent escalate", factoryd.BriefAsk, func(t *testing.T, b factoryd.BriefText) (string, factoryd.Task) {
			g := newDigest(t, 0, func(c *factoryd.Task) { c.Track = policy.TrackDirect })
			u6Repo(g)
			u6LabelGateway(g, "false")
			card, _, err := g.pg.Task(t.Context(), cardID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := g.r.AdmitAsk(t.Context(), card, factoryd.AgentAsk{Kind: "question", Question: b.Title, Reason: b.Why}); err != nil {
				return err.Error(), factoryd.Task{}
			}
			return "", factoryd.Task{Why: b.Why}
		}},
	} {
		t.Run(door.name+" refuses the live title", func(t *testing.T) {
			refusal, filed := door.file(t, u6LiveBrief)
			if filed.ID != "" {
				t.Fatalf("the live title filed %+v", filed)
			}
			u6CarriesCheck(t, refusal, u6LiveBrief, door.job)
		})
		t.Run(door.name+" files the accepted brief", func(t *testing.T) {
			refusal, filed := door.file(t, u6AcceptedBrief)
			summary := u6AcceptedBrief.Summary
			if door.job == factoryd.BriefAsk {
				summary = ""
			}
			if refusal != "" || filed.Why != u6AcceptedBrief.Why || filed.Summary != summary || filed.BriefUnchecked {
				t.Fatalf("the accepted brief: refusal %q, stored why %q, summary %q, unchecked %v", refusal, filed.Why, filed.Summary, filed.BriefUnchecked)
			}
		})
	}
}

// A writer the door refuses three times files its last text on the third try, marked unchecked, each door counting the tries
// of one filing: the planner's plan and the delegate hand-over of one parent.
func TestThePlannersThirdRefusedTryFilesMarkedUnchecked(t *testing.T) {
	p := u6NewPlanner(t, nil)
	for try := 1; try < factoryd.BriefTries; try++ {
		if refusal, _ := p.filePlanCard(u6LiveBrief); refusal == "" {
			t.Fatalf("plan try %d filed", try)
		}
	}
	refusal, card := p.filePlanCard(u6LiveBrief)
	if refusal != "" || card.ID == "" || !card.BriefUnchecked || factoryd.CardTitle(card) != u6Title2100 || card.Why != u6LiveBrief.Why {
		t.Fatalf("the third plan try: refusal %q, card %+v", refusal, card)
	}
	rev, ok, err := p.pg.PlanRevision(t.Context(), u6PlanID, 1)
	var stored factoryd.Plan
	if err != nil || !ok || json.Unmarshal(rev.Plan, &stored) != nil {
		t.Fatalf("the stored revision: %v, found %v", err, ok)
	}
	for _, c := range stored.Cards {
		if c.Key == "links-api" && !c.Unchecked {
			t.Fatalf("the stored revision lacks the card's mark: %+v", c)
		}
		if c.Key != "links-api" && c.Unchecked {
			t.Fatalf("the stored revision marks %s unchecked", c.Key)
		}
	}
}

func TestTheThirdRefusedDelegateTryFilesMarkedUnchecked(t *testing.T) {
	post, d := u6DelegateDoor(t)
	for try := 1; try < factoryd.BriefTries; try++ {
		if code, _, body := post(u6LiveBrief); code != http.StatusBadRequest {
			t.Fatalf("delegate try %d = %d %s", try, code, body)
		}
	}
	code, _, body := post(u6LiveBrief)
	if child, _ := d.filed(code, body); !child.BriefUnchecked || factoryd.CardTitle(child) != u6Title2100 {
		t.Fatalf("the third delegate try filed %+v", child)
	}
	if code, _, body = post(u6LiveBrief); code != http.StatusBadRequest {
		t.Fatalf("the next filing's first try = %d %s, want its own count", code, body)
	}
}

// A session's delegates count together, whatever each title: a rewrite is the same writer's next try.
func TestADelegatesRewriteIsTheSameWritersNextTry(t *testing.T) {
	post, d := u6DelegateDoor(t)
	titled := func(n int) factoryd.BriefText {
		b := u6LiveBrief
		b.Title = fmt.Sprintf("The doClose refusal narrowed, rewrite %d: the review finding answered on branch card/2084", n)
		return b
	}
	for try := 1; try < factoryd.BriefTries; try++ {
		if code, _, body := post(titled(try)); code != http.StatusBadRequest {
			t.Fatalf("delegate titled anew, try %d = %d %s", try, code, body)
		}
	}
	code, _, body := post(titled(factoryd.BriefTries))
	if child, _ := d.filed(code, body); !child.BriefUnchecked || factoryd.CardTitle(child) != titled(factoryd.BriefTries).Title {
		t.Fatalf("the third title's try filed %+v, want it marked unchecked", child)
	}
}

// A planner card without a title is refused once, by the door, on every try: no issue carries an empty title.
func TestAnUntitledPlanCardIsRefusedOnce(t *testing.T) {
	p := u6NewPlanner(t, nil)
	untitled := u6AcceptedBrief
	untitled.Title = ""
	for try := 1; try <= factoryd.BriefTries; try++ {
		if refusal, _ := p.filePlanCard(untitled); refusal != "plan: card links-api: The title is empty. Write it in 1 to 70 characters." {
			t.Fatalf("try %d: findings %q", try, refusal)
		}
	}
}

// A planner card's section is a path of the document repository with a heading. A section that does not resolve is refused
// in one sentence on every try, and one that resolves files.
func TestAPlanCardsSectionMustResolve(t *testing.T) {
	p := u6NewPlanner(t, map[string]string{"docs/plan.md": "# Plan\n\n## Phase B\n\nThe board.\n", "docs/notes.md": "# Notes\n", "guide/notes.md": "# Notes\n"})
	section := func(s string) []string {
		pl := u6WithBrief(u6AcceptedBrief)
		pl.Cards[1].Section = s
		return p.file(pl).Findings
	}
	for _, tc := range []struct{ section, want string }{
		{"docs/plan.md#phase-c", "plan: card links-api: The document docs/plan.md has no heading phase-c. Drop the section, or name a heading that exists."},
		{"docs/none.md#phase-b", "plan: card links-api: There is no document docs/none.md. Drop the section, or name a document that exists."},
		{"docs/none.md", "plan: card links-api: There is no document docs/none.md. Drop the section, or name a document that exists."},
		{"notes.md#notes", "plan: card links-api: The section notes.md matches 2 documents (docs/notes.md, guide/notes.md): drop the section, or name one path from the repository's root."},
		{"internal/links/links.go#redirect", "plan: card links-api: The section internal/links/links.go#redirect is in no markdown document: drop the section, or name a heading of a document."},
		{"#phase-b", "plan: card links-api: The section #phase-b is in no markdown document: drop the section, or name a heading of a document."},
	} {
		for try := 1; try <= factoryd.BriefTries; try++ {
			if got := section(tc.section); len(got) != 1 || got[0] != tc.want {
				t.Fatalf("section %s, try %d: findings %q, want %q", tc.section, try, got, tc.want)
			}
		}
	}
	if got := section("docs/plan.md#phase-b"); len(got) != 0 {
		t.Fatalf("a section that resolves: findings %q", got)
	}
}

// A section label and the steps of a body are the writer's words, not a part of a document: only the label is refused.
func TestASectionLabelIsRefusedButTheStepsOfABodyAreNot(t *testing.T) {
	labelled := u6AcceptedBrief
	labelled.Summary = "It narrows the refusal, as phase B of the plan says. A test closes a plan with none."
	labelled.Body = "Step 1 reads the plan. Step 2 closes it."
	want := []string{"'phase B' names a part of a document. Link it as [words](path#heading), or say what it is."}
	if lines := factoryd.CheckBrief(labelled, factoryd.BriefWork, u6BriefRefs{}); fmt.Sprint(lines) != fmt.Sprint(want) {
		t.Fatalf("a section label in the summary and steps in the body: %q, want %q", lines, want)
	}
}
