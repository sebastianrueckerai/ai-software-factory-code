package digest_test

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/gateway"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/kernel"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
)

// briefCarriesCheck fails t unless refusal carries every line CheckBrief writes for b as job, so the writer reads the door's own words.
func briefCarriesCheck(t *testing.T, refusal string, b factoryd.BriefText, job factoryd.BriefJob) {
	t.Helper()
	lines := factoryd.CheckBrief(b, job, briefBriefRefs{})
	if len(lines) == 0 {
		t.Fatalf("CheckBrief passes %+v", b)
	}
	for _, l := range lines {
		if !strings.Contains(refusal, l) {
			t.Errorf("the refusal %q lacks %q", refusal, l)
		}
	}
}

// briefDelegateDoor is a delegate hand-over of card t-parent whose tries count per parent; post sends the brief b.
func briefDelegateDoor(t *testing.T) (post func(b factoryd.BriefText) (int, http.Header, string), d *briefDelegation) {
	t.Helper()
	d = briefNewDelegation(t, nil)
	return func(b factoryd.BriefText) (int, http.Header, string) {
		body, _ := json.Marshal(map[string]any{"task_id": "t-parent", "title": b.Title, "why": b.Why, "summary": b.Summary,
			"brief": "In store.go add an index on the priority column; a test reads it.", "acceptance": []string{"TestPriorityIndex passes"}})
		rr := briefServe(d.handler, http.MethodPost, "/internal/delegations", string(body))
		return rr.Code, rr.Header(), rr.Body.String()
	}, d
}

// Every filing door of the factory checks the brief its writer wrote. A bad brief comes back as the door's refusal with
// CheckBrief's words, and an accepted one files with its why line and summary stored.
func TestEveryFilingDoorChecksTheBrief(t *testing.T) {
	for _, door := range []struct {
		name string
		job  factoryd.BriefJob
		file func(t *testing.T, b factoryd.BriefText) (string, kernel.Task)
	}{
		{"planner card", factoryd.BriefWork, func(t *testing.T, b factoryd.BriefText) (string, kernel.Task) {
			return briefNewPlanner(t, nil).filePlanCard(b)
		}},
		{"delegate", factoryd.BriefWork, func(t *testing.T, b factoryd.BriefText) (string, kernel.Task) {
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
		{"chat escalate", factoryd.BriefAsk, func(t *testing.T, b factoryd.BriefText) (string, kernel.Task) {
			g := bareDigest(t, 0)
			briefMaintenance(g)
			briefRepo(g)
			card, err := factoryd.EscalateToHuman(factoryd.WithBriefTry(t.Context(), 1), g.pg, g.f, kernel.Repo{Owner: "sf", Name: "app"},
				factoryd.HumanQuestion{Ask: b.Title, Why: b.Why, Info: "i", Recommendation: "r", Choices: []factoryd.QuestionChoice{{Value: "a", Label: "a"}, {Value: "b", Label: "b"}}},
				"sebastian", kernel.Task{Source: kernel.SourceChat})
			var no *factoryd.BriefRefusal
			if errors.As(err, &no) {
				return no.Error(), kernel.Task{}
			}
			if err != nil {
				t.Fatal(err)
			}
			return "", card
		}},
		{"agent escalate", factoryd.BriefAsk, func(t *testing.T, b factoryd.BriefText) (string, kernel.Task) {
			g := newDigest(t, 0, func(c *kernel.Task) { c.Track = policy.TrackDirect })
			briefRepo(g)
			briefLabelGateway(g, "false")
			card, _, err := g.pg.Task(t.Context(), cardID)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := g.r.AdmitAsk(t.Context(), card, factoryd.AgentAsk{Kind: "question", Question: b.Title, Reason: b.Why}); err != nil {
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
			if door.job == factoryd.BriefAsk {
				summary = ""
			}
			if refusal != "" || filed.Why != briefAcceptedBrief.Why || filed.Summary != summary || filed.BriefUnchecked {
				t.Fatalf("the accepted brief: refusal %q, stored why %q, summary %q, unchecked %v", refusal, filed.Why, filed.Summary, filed.BriefUnchecked)
			}
		})
	}
}
