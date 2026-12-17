package digest_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/brief"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/cases"
)

// briefTitle2100 is a live title of the board that a brief must not carry.
const briefTitle2100 = "The doClose refusal narrowed to plans that hold criteria: the review finding answered on branch card/2084"

// briefAcceptedBrief is a brief every door files.
var briefAcceptedBrief = brief.Text{Title: "Narrow the close refusal to plans that hold criteria", Why: "So a plan with no criteria closes without a waiver.",
	Summary: "The console refuses to close a plan while criteria are open. This card limits the refusal to plans that hold criteria. A test closes a plan with none and one with two."}

// briefLiveBrief is card #2100's live title with the accepted why line and summary: the door refuses the title alone.
var briefLiveBrief = brief.Text{Title: briefTitle2100, Why: briefAcceptedBrief.Why, Summary: briefAcceptedBrief.Summary}

// briefNoRefs resolves no reference and finds one ask in every text: the
// briefs above name no reference.
type briefNoRefs struct{}

func (briefNoRefs) Issue(int) (string, string, bool) { return "", "", false }
func (briefNoRefs) Files(string) []string            { return nil }
func (briefNoRefs) Heading(string, string) bool      { return false }
func (briefNoRefs) SeveralAsks(string) bool          { return false }
func (briefNoRefs) Err() error                       { return nil }

// briefCarriesCheck fails t unless refusal carries every line brief.Check writes for b as job, so the writer reads the door's own words.
func briefCarriesCheck(t *testing.T, refusal string, b brief.Text, job brief.Job) {
	t.Helper()
	lines := brief.Check(b, job, briefNoRefs{})
	if len(lines) == 0 {
		t.Fatalf("brief.Check passes %+v", b)
	}
	for _, l := range lines {
		if !strings.Contains(refusal, l) {
			t.Errorf("the refusal %q lacks %q", refusal, l)
		}
	}
}

// briefDelegateDoor is a delegate hand-over of card t-parent whose tries count per parent; post sends the brief b.
func briefDelegateDoor(t *testing.T) (post func(b brief.Text) (int, http.Header, string), d *briefDelegation) {
	t.Helper()
	d = briefNewDelegation(t, nil)
	return func(b brief.Text) (int, http.Header, string) {
		body, _ := json.Marshal(map[string]any{"task_id": "t-parent", "title": b.Title, "why": b.Why, "summary": b.Summary,
			"brief": "In store.go add an index on the priority column; a test reads it.", "acceptance": []string{"TestPriorityIndex passes"}})
		rr := briefServe(d.handler, http.MethodPost, "/internal/delegations", string(body))
		return rr.Code, rr.Header(), rr.Body.String()
	}, d
}

// Every filing door of the factory checks the brief its writer wrote. A bad brief comes back as the door's refusal with
// brief.Check's words, and an accepted one files with its why line and summary stored.
func TestEveryFilingDoorChecksTheBrief(t *testing.T) {
	for _, door := range []struct {
		name string
		job  brief.Job
		file func(t *testing.T, b brief.Text) (string, kernel.Task)
	}{
		{"planner card", brief.Work, func(t *testing.T, b brief.Text) (string, kernel.Task) {
			return briefNewPlanner(t).filePlanCard(b)
		}},
		{"delegate", brief.Work, func(t *testing.T, b brief.Text) (string, kernel.Task) {
			post, d := briefDelegateDoor(t)
			code, header, body := post(b)
			if code != http.StatusCreated {
				if header.Get(gateway.HeaderDecision) != gateway.RefusedBrief {
					t.Errorf("the refusal's decision = %q, want the door's", header.Get(gateway.HeaderDecision))
				}
				return body, kernel.Task{}
			}
			child, _ := d.filed(code, body)
			return "", child
		}},
		{"chat escalate", brief.Ask, func(t *testing.T, b brief.Text) (string, kernel.Task) {
			g := bareDigest(t, 0)
			briefMaintenance(g)
			briefRepo(g)
			card, err := factoryd.EscalateToHuman(brief.WithTry(t.Context(), 1), g.pg, g.f, kernel.Repo{Owner: "sf", Name: "app"},
				cases.HumanQuestion{Ask: b.Title, Why: b.Why, Info: "i", Recommendation: "r", Choices: []cases.QuestionChoice{{Value: "a", Label: "a"}, {Value: "b", Label: "b"}}},
				"sebastian", kernel.Task{Source: kernel.SourceChat})
			var no *brief.Refusal
			if errors.As(err, &no) {
				return no.Error(), kernel.Task{}
			}
			if err != nil {
				t.Fatal(err)
			}
			return "", card
		}},
		{"agent escalate", brief.Ask, func(t *testing.T, b brief.Text) (string, kernel.Task) {
			g := newDigest(t, 0, func(c *kernel.Task) { c.Track = policy.TrackDirect })
			briefRepo(g)
			briefLabelGateway(g, "false")
			card, _, err := g.pg.Task(t.Context(), cardID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := g.r.AdmitAsk(t.Context(), card, cases.AgentAsk{Kind: "question", Question: b.Title, Reason: b.Why}); err != nil {
				return err.Error(), kernel.Task{}
			}
			return "", kernel.Task{Why: b.Why}
		}},
	} {
		t.Run(door.name+" refuses the live title", func(t *testing.T) {
			refusal, filed := door.file(t, briefLiveBrief)
			if filed.ID != "" {
				t.Fatalf("the live title filed %+v", filed)
			}
			briefCarriesCheck(t, refusal, briefLiveBrief, door.job)
		})
		t.Run(door.name+" files the accepted brief", func(t *testing.T) {
			refusal, filed := door.file(t, briefAcceptedBrief)
			summary := briefAcceptedBrief.Summary
			if door.job == brief.Ask {
				summary = ""
			}
			if refusal != "" || filed.Why != briefAcceptedBrief.Why || filed.Summary != summary || filed.BriefUnchecked {
				t.Fatalf("the accepted brief: refusal %q, stored why %q, summary %q, unchecked %v", refusal, filed.Why, filed.Summary, filed.BriefUnchecked)
			}
		})
	}
}
