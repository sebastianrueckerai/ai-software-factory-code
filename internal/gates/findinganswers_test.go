package gates_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sebastianrueckerai/ai-software-factory-code/internal/answers"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/factoryd"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/policy"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/carddigest"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/gateresults"
	"github.com/sebastianrueckerai/ai-software-factory-code/internal/words/stepnames"
)

// f3108 is the finding round 1 of card #3108's review raised.
const f3108 = "The diff only adds a canned proof-judgment answer and a test in cmd/fake-provider/main.go and cmd/fake-provider/main_test.go. " +
	"Nothing in it addresses the card: the 5xx rate on factory-gateway comes from 30 `model big: upstream 500` and 6 `model small: upstream 500` spans on `POST /v1/chat/completions`. " +
	"Investigate the upstream 500s on the gateway's /v1/chat/completions path (the real providers behind model big and small) and fix or explain them."

// refuted3108 is session 3's answer to it, its evidence as code read it
// from the session's record.
var refuted3108 = factoryd.FindingAnswerStep{Finding: carddigest.FindingID(f3108), Text: f3108, Answer: factoryd.FindingRefuted, By: "agent", Session: "s-781837d0eda7",
	Why:      "The load test project's models big and small go to the scripted provider, whose missing answer made every 500; the change adds it.",
	Evidence: []answers.CheckEvidence{{Kind: "record", Text: "model_alias_target: scripted"}, {Kind: "record", Text: "no canned answer proofs.json"}},
	Read: []string{"record 41: the tool read, its result: model_alias_target: scripted",
		"record 87: the command $ kubectl -n platform logs deploy/litellm (exit 0), its output: litellm.InternalServerError: OpenAIException - no canned answer proofs.json"}}

// appendSteps adds steps to the card's timeline, as factoryd writes them.
func appendSteps(r *rig, steps ...map[string]any) {
	r.t.Helper()
	tl := r.timeline()
	for _, s := range steps {
		b, err := json.Marshal(s)
		if err != nil {
			r.t.Fatal(err)
		}
		tl += string(b) + "\n"
	}
	if err := r.objects.Put(r.t.Context(), "sessions/"+r.task+"/timeline.jsonl", []byte(tl)); err != nil {
		r.t.Fatal(err)
	}
}

// answerStep is a finding_answer line of a.
func answerStep(a factoryd.FindingAnswerStep) map[string]any {
	b, _ := json.Marshal(a)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	m["step"] = factoryd.StepFindingAnswer
	return m
}

// Round 2 of card #3108's review reads round 1's finding by its id with
// the session's refutation and the two record lines code read for it, and
// rules on it by that id: a withdrawal ends the finding, a kept finding
// stands in its own words, so its id does not change.
func TestTheReviewRulesOnARefutationByTheFindingsID(t *testing.T) {
	id := carddigest.FindingID(f3108)
	round1 := gateresults.Review{Verdict: "concerns", Summary: "The change teaches the fake model provider to answer the proof judgment.", Findings: []string{f3108}, Commit: "3d62afa"}
	for _, tc := range []struct {
		name, answer, verdict string
		findings              []string
	}{
		{"withdrawn", `{"summary":"the refutation holds","findings":[],"strict_improvement":true,"last_findings":[{"id":"` + id + `","verdict":"withdrawn","why":"the router's log shows the scripted provider's 500s"}]}`,
			"approve", nil},
		{"kept", `{"summary":"the 500s stand","findings":[],"strict_improvement":false,"last_findings":[{"id":"` + id + `","verdict":"kept","why":"no trace ties the spans to the fake provider"}]}`,
			"concerns", []string{f3108}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := g1ReviewRig(t, g1Makefile)
			appendSteps(r, map[string]any{"step": "model_review", "verdict": "concerns", "findings": []string{f3108}, "round": 1}, answerStep(refuted3108))
			r.gateway.answer(tc.answer)
			rv, err := run[gateresults.Review](t, r, stepnames.ActivityModelReview, r.task, r.pull(), r.head,
				gateresults.GateResults{Policy: gateresults.PolicyGate{Class: "normal", Outcome: policy.OutcomeAuto}}, []gateresults.Review{round1}, 2)
			if err != nil {
				t.Fatal(err)
			}
			calls := r.gateway.asked()
			if len(calls) != 1 {
				t.Fatalf("%d calls, want one", len(calls))
			}
			for _, want := range []string{`"id":"` + id + `"`, `"answer":"refuted"`, "model_alias_target: scripted", "no canned answer proofs.json", "Rule on each by its id in last_findings"} {
				if !strings.Contains(calls[0].user+calls[0].system, want) {
					t.Errorf("the round's call lacks %q", want)
				}
			}
			if rv.Verdict != tc.verdict || !slices.Equal(rv.Findings, tc.findings) {
				t.Fatalf("review %s %q, want %s %q", rv.Verdict, rv.Findings, tc.verdict, tc.findings)
			}
			// a finding kept against a refutation code read is the models'
			// disagreement, which a human decides
			var disputed []gateresults.DisputedFinding
			if tc.name == "kept" {
				disputed = []gateresults.DisputedFinding{{ID: id, Text: f3108, By: "agent", Refuted: refuted3108.Why, Evidence: refuted3108.Read,
					Kept: "no trace ties the spans to the fake provider"}}
			}
			if !reflect.DeepEqual(rv.Disputed, disputed) {
				t.Errorf("disputed %+v, want %+v", rv.Disputed, disputed)
			}
		})
	}
}
